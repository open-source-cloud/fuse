package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

// PackageRepository implements PackageRepository backed by PostgreSQL + ObjectStore.
type PackageRepository struct {
	repositories.PackageRepository
	pool        *pgxpool.Pool
	store       objectstore.ObjectStore
	definitions *repositories.DefinitionCache
}

// NewPackageRepository creates a new PostgreSQL-backed PackageRepository.
func NewPackageRepository(pool *pgxpool.Pool, store objectstore.ObjectStore) repositories.PackageRepository {
	return &PackageRepository{pool: pool, store: store, definitions: repositories.NewDefinitionCache(store)}
}

const fusePkgPrefix = "fuse/pkg/"

// packageObjectKey maps business package_id to object-store key under the store root.
// Built-in packages use id fuse/pkg/<name> but are stored as packages/<name>/definition.json.
func packageObjectKey(id string) string {
	if strings.HasPrefix(id, fusePkgPrefix) {
		suffix := strings.TrimPrefix(id, fusePkgPrefix)
		if suffix != "" {
			return fmt.Sprintf("packages/%s/definition.json", suffix)
		}
	}
	return fmt.Sprintf("packages/%s/definition.json", id)
}

// FindByID retrieves a package by its business ID.
func (r *PackageRepository) FindByID(id string) (*workflow.Package, error) {
	ctx := context.Background()

	var def repositories.DefinitionRef
	err := r.pool.QueryRow(ctx,
		`SELECT definition_ref, updated_at FROM packages WHERE package_id = $1`, id,
	).Scan(&def.Key, &def.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, repositories.ErrPackageNotFound
		}
		return nil, fmt.Errorf("postgres/package: find by id: %w", err)
	}

	data, err := r.definitions.Get(ctx, def.Key, def.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("postgres/package: get object %q: %w", def.Key, err)
	}
	pkg, err := workflow.DecodePackage(data)
	if err != nil {
		return nil, fmt.Errorf("postgres/package: decode package %q: %w", id, err)
	}
	return pkg, nil
}

// FindAll retrieves all packages. One whose definition is gone from the object store is left out, so
// it does not hide the others.
func (r *PackageRepository) FindAll() ([]*workflow.Package, error) {
	ctx := context.Background()

	ids, defs, err := r.definitionRefs(ctx)
	if err != nil {
		return nil, err
	}
	definitions, err := r.definitions.GetAll(ctx, defs)
	if err != nil {
		return nil, fmt.Errorf("postgres/package: %w", err)
	}

	pkgs := make([]*workflow.Package, 0, len(ids))
	for i, data := range definitions {
		if data == nil {
			log.Error().Str("package", ids[i]).Str("key", defs[i].Key).Msg("package left out of the list: its definition is missing")
			continue
		}
		pkg, err := workflow.DecodePackage(data)
		if err != nil {
			return nil, fmt.Errorf("postgres/package: decode package %q: %w", ids[i], err)
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs, nil
}

// definitionRefs returns the id of every package and where its definition is.
func (r *PackageRepository) definitionRefs(ctx context.Context) (ids []string, defs []repositories.DefinitionRef, err error) {
	rows, err := r.pool.Query(ctx, `SELECT package_id, definition_ref, updated_at FROM packages ORDER BY id`)
	if err != nil {
		return nil, nil, fmt.Errorf("postgres/package: find all: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var id string
		var def repositories.DefinitionRef
		if err := rows.Scan(&id, &def.Key, &def.UpdatedAt); err != nil {
			return nil, nil, fmt.Errorf("postgres/package: scan row: %w", err)
		}
		ids = append(ids, id)
		defs = append(defs, def)
	}
	return ids, defs, rows.Err()
}

// UpdatedAt returns when each package was last saved.
func (r *PackageRepository) UpdatedAt() (map[string]time.Time, error) {
	rows, err := r.pool.Query(context.Background(), `SELECT package_id, updated_at FROM packages`)
	if err != nil {
		return nil, fmt.Errorf("postgres/package: updated at: %w", err)
	}
	defer rows.Close()

	updated := make(map[string]time.Time)
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("postgres/package: updated at scan: %w", err)
		}
		updated[id] = at
	}
	return updated, rows.Err()
}

// Save persists a package definition to the object store and metadata to PostgreSQL.
func (r *PackageRepository) Save(pkg *workflow.Package) error {
	ctx := context.Background()

	objKey := packageObjectKey(pkg.ID)
	data, err := pkg.Encode()
	if err != nil {
		return fmt.Errorf("postgres/package: encode package: %w", err)
	}
	if err := r.store.Put(ctx, objKey, data); err != nil {
		return fmt.Errorf("postgres/package: put package: %w", err)
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres/package: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, `
		INSERT INTO packages (package_id, definition_ref, created_at, updated_at)
		VALUES ($1, $2, NOW(), NOW())
		ON CONFLICT (package_id) DO UPDATE SET
			definition_ref = EXCLUDED.definition_ref,
			updated_at = NOW()
	`, pkg.ID, objKey)
	if err != nil {
		return fmt.Errorf("postgres/package: upsert: %w", err)
	}

	// Refresh tags
	_, err = tx.Exec(ctx, `DELETE FROM package_tags WHERE package_id = $1`, pkg.ID)
	if err != nil {
		return fmt.Errorf("postgres/package: delete tags: %w", err)
	}
	for k, v := range pkg.Tags {
		_, err = tx.Exec(ctx,
			`INSERT INTO package_tags (package_id, key, value) VALUES ($1, $2, $3)`,
			pkg.ID, k, v)
		if err != nil {
			return fmt.Errorf("postgres/package: insert tag: %w", err)
		}
	}

	// Refresh functions index
	_, err = tx.Exec(ctx, `DELETE FROM package_functions WHERE package_id = $1`, pkg.ID)
	if err != nil {
		return fmt.Errorf("postgres/package: delete functions: %w", err)
	}
	for _, fn := range pkg.Functions {
		_, err = tx.Exec(ctx,
			`INSERT INTO package_functions (package_id, function_id, transport) VALUES ($1, $2, $3)`,
			pkg.ID, fn.ID, fn.Metadata.Transport)
		if err != nil {
			return fmt.Errorf("postgres/package: insert function: %w", err)
		}
	}

	return tx.Commit(ctx)
}

// Delete removes a package by its business ID.
func (r *PackageRepository) Delete(id string) error {
	ctx := context.Background()

	// Cascading deletes handle package_tags and package_functions
	result, err := r.pool.Exec(ctx, `DELETE FROM packages WHERE package_id = $1`, id)
	if err != nil {
		return fmt.Errorf("postgres/package: delete: %w", err)
	}

	if result.RowsAffected() == 0 {
		return nil
	}
	// A package called "logic" has the same key as the built-in fuse/pkg/logic, whose definition stays.
	var shared bool
	if err := r.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM packages WHERE definition_ref = $1)`, packageObjectKey(id),
	).Scan(&shared); err == nil && !shared {
		_ = r.store.Delete(ctx, packageObjectKey(id))
	}
	return nil
}
