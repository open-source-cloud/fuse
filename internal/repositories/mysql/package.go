package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageRepository implements PackageRepository backed by MySQL + ObjectStore.
type PackageRepository struct {
	repositories.PackageRepository
	db          *sql.DB
	store       objectstore.ObjectStore
	definitions *repositories.DefinitionCache
}

// NewPackageRepository creates a new MySQL-backed PackageRepository.
func NewPackageRepository(db *sql.DB, store objectstore.ObjectStore) repositories.PackageRepository {
	return &PackageRepository{db: db, store: store, definitions: repositories.NewDefinitionCache(store)}
}

const fusePkgPrefix = "fuse/pkg/"

// packageObjectKey maps business package_id to object-store key under the store root.
// Built-in packages use id fuse/pkg/<name> but are stored as packages/<name>/definition.json,
// the same keys the postgres driver uses, so both drivers can share one object store.
func packageObjectKey(id string) string {
	if suffix, ok := strings.CutPrefix(id, fusePkgPrefix); ok && suffix != "" {
		return fmt.Sprintf("packages/%s/definition.json", suffix)
	}
	return fmt.Sprintf("packages/%s/definition.json", id)
}

// FindByID retrieves a package by its business ID.
func (r *PackageRepository) FindByID(id string) (*workflow.Package, error) {
	ctx := context.Background()

	var def repositories.DefinitionRef
	err := r.db.QueryRowContext(ctx,
		`SELECT definition_ref, updated_at FROM packages WHERE package_id = ?`, id,
	).Scan(&def.Key, &def.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, repositories.ErrPackageNotFound
		}
		return nil, fmt.Errorf("mysql/package: find by id: %w", err)
	}

	data, err := r.definitions.Get(ctx, def.Key, def.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("mysql/package: get object %q: %w", def.Key, err)
	}
	pkg, err := workflow.DecodePackage(data)
	if err != nil {
		return nil, fmt.Errorf("mysql/package: decode package %q: %w", id, err)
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
		return nil, fmt.Errorf("mysql/package: %w", err)
	}

	pkgs := make([]*workflow.Package, 0, len(ids))
	for i, data := range definitions {
		if data == nil {
			log.Error().Str("package", ids[i]).Str("key", defs[i].Key).Msg("package left out of the list: its definition is missing")
			continue
		}
		pkg, err := workflow.DecodePackage(data)
		if err != nil {
			return nil, fmt.Errorf("mysql/package: decode package %q: %w", ids[i], err)
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs, nil
}

// UpdatedAt returns when each package was last saved.
func (r *PackageRepository) UpdatedAt() (map[string]time.Time, error) {
	rows, err := r.db.QueryContext(context.Background(), `SELECT package_id, updated_at FROM packages`)
	if err != nil {
		return nil, fmt.Errorf("mysql/package: updated at: %w", err)
	}
	defer func() { _ = rows.Close() }()

	updated := make(map[string]time.Time)
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("mysql/package: updated at scan: %w", err)
		}
		updated[id] = at
	}
	return updated, rows.Err()
}

// definitionRefs returns the id of every package and where its definition is.
func (r *PackageRepository) definitionRefs(ctx context.Context) (ids []string, defs []repositories.DefinitionRef, err error) {
	rows, err := r.db.QueryContext(ctx, `SELECT package_id, definition_ref, updated_at FROM packages ORDER BY id`)
	if err != nil {
		return nil, nil, fmt.Errorf("mysql/package: find all: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var id string
		var def repositories.DefinitionRef
		if err := rows.Scan(&id, &def.Key, &def.UpdatedAt); err != nil {
			return nil, nil, fmt.Errorf("mysql/package: scan row: %w", err)
		}
		ids = append(ids, id)
		defs = append(defs, def)
	}
	return ids, defs, rows.Err()
}

// Save persists a package definition to the object store and metadata to MySQL.
func (r *PackageRepository) Save(pkg *workflow.Package) error {
	ctx := context.Background()

	objKey := packageObjectKey(pkg.ID)
	data, err := pkg.Encode()
	if err != nil {
		return fmt.Errorf("mysql/package: encode package: %w", err)
	}
	if err := r.store.Put(ctx, objKey, data); err != nil {
		return fmt.Errorf("mysql/package: put package: %w", err)
	}

	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		var err error

		_, err = tx.ExecContext(ctx, `
			INSERT INTO packages (package_id, definition_ref, created_at, updated_at)
			VALUES (?, ?, NOW(6), NOW(6)) AS new
			ON DUPLICATE KEY UPDATE
				definition_ref = new.definition_ref,
				updated_at = NOW(6)
		`, pkg.ID, objKey)
		if err != nil {
			return fmt.Errorf("mysql/package: upsert: %w", err)
		}

		if _, err = tx.ExecContext(ctx, `DELETE FROM package_tags WHERE package_id = ?`, pkg.ID); err != nil {
			return fmt.Errorf("mysql/package: delete tags: %w", err)
		}
		for k, v := range pkg.Tags {
			if _, err = tx.ExecContext(ctx,
				"INSERT INTO package_tags (package_id, `key`, `value`) VALUES (?, ?, ?)",
				pkg.ID, k, v); err != nil {
				return fmt.Errorf("mysql/package: insert tag: %w", err)
			}
		}

		if _, err = tx.ExecContext(ctx, `DELETE FROM package_functions WHERE package_id = ?`, pkg.ID); err != nil {
			return fmt.Errorf("mysql/package: delete functions: %w", err)
		}
		for _, fn := range pkg.Functions {
			if _, err = tx.ExecContext(ctx,
				`INSERT INTO package_functions (package_id, function_id, transport) VALUES (?, ?, ?)`,
				pkg.ID, fn.ID, string(fn.Metadata.Transport)); err != nil {
				return fmt.Errorf("mysql/package: insert function: %w", err)
			}
		}

		return nil
	})
}

// Delete removes a package by its business ID; tags and functions cascade.
func (r *PackageRepository) Delete(id string) error {
	ctx := context.Background()

	res, err := r.db.ExecContext(ctx, `DELETE FROM packages WHERE package_id = ?`, id)
	if err != nil {
		return fmt.Errorf("mysql/package: delete: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	// A package called "logic" has the same key as the built-in fuse/pkg/logic, whose definition stays.
	var shared bool
	if err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM packages WHERE definition_ref = ?)`, packageObjectKey(id),
	).Scan(&shared); err == nil && !shared {
		_ = r.store.Delete(ctx, packageObjectKey(id))
	}
	return nil
}
