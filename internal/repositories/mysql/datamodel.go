package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// DataModelRepository is a DataModelRepository backed by MySQL, with the schemas in the object
// store (ADR-0060).
type DataModelRepository struct {
	db    *sql.DB
	store objectstore.ObjectStore
}

// compile-time assertion.
var _ repositories.DataModelRepository = (*DataModelRepository)(nil)

// NewDataModelRepository creates a new MySQL-backed DataModelRepository.
func NewDataModelRepository(db *sql.DB, store objectstore.ObjectStore) repositories.DataModelRepository {
	return &DataModelRepository{db: db, store: store}
}

// Find returns one version of a model, or the latest when version is 0.
func (r *DataModelRepository) Find(id string, version int) (*datamodel.Model, error) {
	ctx := context.Background()
	m := &datamodel.Model{ID: id}
	var ref string
	err := r.db.QueryRowContext(ctx, `
		SELECT v.version, v.title, v.description, v.created_at, v.definition_ref
		FROM data_models m
		JOIN data_model_versions v ON v.data_model_id = m.id
		WHERE m.model_id = ? AND (? = 0 OR v.version = ?)
		ORDER BY v.version DESC
		LIMIT 1
	`, id, version, version).Scan(&m.Version, &m.Title, &m.Description, &m.CreatedAt, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, datamodel.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mysql/datamodel: find: %w", err)
	}
	if m.Schema, err = r.store.Get(ctx, ref); err != nil {
		return nil, fmt.Errorf("mysql/datamodel: get object %q: %w", ref, err)
	}
	return m, nil
}

// List returns the latest version of every model, by id and without the schema.
func (r *DataModelRepository) List() ([]*datamodel.Model, error) {
	return r.list(`
		SELECT m.model_id, v.version, v.title, v.description, v.created_at
		FROM data_models m
		JOIN data_model_versions v ON v.data_model_id = m.id
		WHERE v.version = (SELECT MAX(l.version) FROM data_model_versions l WHERE l.data_model_id = m.id)
		ORDER BY m.model_id
	`)
}

// ListVersions returns the versions of a model, newest first and without the schema.
func (r *DataModelRepository) ListVersions(id string) ([]*datamodel.Model, error) {
	versions, err := r.list(`
		SELECT m.model_id, v.version, v.title, v.description, v.created_at
		FROM data_models m
		JOIN data_model_versions v ON v.data_model_id = m.id
		WHERE m.model_id = ?
		ORDER BY v.version DESC
	`, id)
	if err == nil && len(versions) == 0 {
		return nil, datamodel.ErrNotFound
	}
	return versions, err
}

func (r *DataModelRepository) list(query string, args ...any) ([]*datamodel.Model, error) {
	rows, err := r.db.QueryContext(context.Background(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/datamodel: list: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]*datamodel.Model, 0)
	for rows.Next() {
		m := &datamodel.Model{}
		if err := rows.Scan(&m.ID, &m.Version, &m.Title, &m.Description, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("mysql/datamodel: list scan: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/datamodel: list rows: %w", err)
	}
	return out, nil
}

// Add saves the model as its next version. The row of the model is locked while the number is
// chosen and the schema is stored, so two saves at once get two versions.
func (r *DataModelRepository) Add(model *datamodel.Model) error {
	ctx := context.Background()
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO data_models (model_id) VALUES (?) AS new ON DUPLICATE KEY UPDATE model_id = new.model_id`,
			model.ID); err != nil {
			return fmt.Errorf("mysql/datamodel: insert model: %w", err)
		}
		var rowID int64
		if err := tx.QueryRowContext(ctx,
			`SELECT id FROM data_models WHERE model_id = ? FOR UPDATE`, model.ID).Scan(&rowID); err != nil {
			return fmt.Errorf("mysql/datamodel: lock model: %w", err)
		}
		var version int
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(version), 0) + 1 FROM data_model_versions WHERE data_model_id = ?`, rowID).Scan(&version); err != nil {
			return fmt.Errorf("mysql/datamodel: next version: %w", err)
		}
		ref, createdAt := repositories.DataModelObjectKey(model.ID, version), time.Now().UTC().Truncate(time.Microsecond)
		if err := r.store.Put(ctx, ref, model.Schema); err != nil {
			return fmt.Errorf("mysql/datamodel: put object: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO data_model_versions (data_model_id, version, title, description, definition_ref, created_at)
			VALUES (?, ?, ?, ?, ?, ?)
		`, rowID, version, model.Title, model.Description, ref, createdAt); err != nil {
			return fmt.Errorf("mysql/datamodel: insert version: %w", err)
		}
		model.Version, model.CreatedAt = version, createdAt
		return nil
	})
}

// Delete removes a model with all its versions, then their schemas.
func (r *DataModelRepository) Delete(id string) error {
	ctx := context.Background()
	versions, err := r.ListVersions(id)
	if err != nil {
		return err
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM data_models WHERE model_id = ?`, id); err != nil {
		return fmt.Errorf("mysql/datamodel: delete: %w", err)
	}
	for _, v := range versions {
		if err := r.store.Delete(ctx, repositories.DataModelObjectKey(id, v.Version)); err != nil {
			return fmt.Errorf("mysql/datamodel: delete object: %w", err)
		}
	}
	return nil
}
