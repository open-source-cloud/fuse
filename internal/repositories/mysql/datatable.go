package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// DataTableRepository is a DataTableRepository backed by MySQL.
type DataTableRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.DataTableRepository = (*DataTableRepository)(nil)

// NewDataTableRepository creates a new MySQL-backed DataTableRepository.
func NewDataTableRepository(db *sql.DB) repositories.DataTableRepository {
	return &DataTableRepository{db: db}
}

const selectDataTables = `
	SELECT t.name, t.data_model, t.driver, t.credential, t.secret, t.environment, t.table_name, t.created_at, t.updated_at, k.field
	FROM data_tables t
	JOIN data_table_keys k ON k.data_table_id = t.id `

// Find returns a table by name.
func (r *DataTableRepository) Find(name string) (*datamodel.DataTable, error) {
	found, err := r.read(selectDataTables+`WHERE t.name = ? ORDER BY k.position`, name)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, datamodel.ErrTableNotFound
	}
	return found[0], nil
}

// List returns every table, by name.
func (r *DataTableRepository) List() ([]*datamodel.DataTable, error) {
	return r.read(selectDataTables + `ORDER BY t.name, k.position`)
}

// read gets one row for each field of a key.
func (r *DataTableRepository) read(query string, args ...any) ([]*datamodel.DataTable, error) {
	rows, err := r.db.QueryContext(context.Background(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/datatable: read: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]*datamodel.DataTable, 0)
	for rows.Next() {
		t := &datamodel.DataTable{}
		var field string
		if err := rows.Scan(&t.Name, &t.DataModel, &t.Driver, &t.Credential, &t.Secret, &t.Environment, &t.Table, &t.CreatedAt, &t.UpdatedAt, &field); err != nil {
			return nil, fmt.Errorf("mysql/datatable: scan: %w", err)
		}
		if len(out) == 0 || out[len(out)-1].Name != t.Name {
			t.CreatedAt, t.UpdatedAt = t.CreatedAt.UTC(), t.UpdatedAt.UTC()
			out = append(out, t)
		}
		last := out[len(out)-1]
		last.Key = append(last.Key, field)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/datatable: rows: %w", err)
	}
	return out, nil
}

// Save inserts the table or replaces the one with its name.
func (r *DataTableRepository) Save(table *datamodel.DataTable) error {
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	var created time.Time
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO data_tables (name, data_model, driver, credential, secret, environment, table_name, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) AS new
			ON DUPLICATE KEY UPDATE data_model = new.data_model, driver = new.driver, credential = new.credential, secret = new.secret,
				environment = new.environment, table_name = new.table_name, updated_at = new.updated_at
		`, table.Name, table.DataModel, table.Driver, table.Credential, table.Secret, table.Environment, table.Table, now, now); err != nil {
			return fmt.Errorf("mysql/datatable: upsert: %w", err)
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id, created_at FROM data_tables WHERE name = ?`, table.Name).Scan(&id, &created); err != nil {
			return fmt.Errorf("mysql/datatable: read id: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM data_table_keys WHERE data_table_id = ?`, id); err != nil {
			return fmt.Errorf("mysql/datatable: clear key: %w", err)
		}
		for position, field := range table.Key {
			if _, err := tx.ExecContext(ctx, `INSERT INTO data_table_keys (data_table_id, position, field) VALUES (?, ?, ?)`, id, position, field); err != nil {
				return fmt.Errorf("mysql/datatable: insert key: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	table.CreatedAt, table.UpdatedAt = created.UTC(), now
	return nil
}

// Delete removes the table from the list. The table in the customer database stays.
func (r *DataTableRepository) Delete(name string) error {
	res, err := r.db.ExecContext(context.Background(), `DELETE FROM data_tables WHERE name = ?`, name)
	if err != nil {
		return fmt.Errorf("mysql/datatable: delete: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return datamodel.ErrTableNotFound
}
