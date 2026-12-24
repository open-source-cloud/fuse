package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// DataTableRepository is a DataTableRepository backed by PostgreSQL.
type DataTableRepository struct {
	pool *pgxpool.Pool
}

// compile-time assertion.
var _ repositories.DataTableRepository = (*DataTableRepository)(nil)

// NewDataTableRepository creates a new PostgreSQL-backed DataTableRepository.
func NewDataTableRepository(pool *pgxpool.Pool) repositories.DataTableRepository {
	return &DataTableRepository{pool: pool}
}

const selectDataTables = `
	SELECT t.name, t.data_model, t.driver, t.credential, t.secret, t.environment, t.table_name, t.created_at, t.updated_at, k.field
	FROM data_tables t
	JOIN data_table_keys k ON k.data_table_id = t.id `

// Find returns a table by name.
func (r *DataTableRepository) Find(name string) (*datamodel.DataTable, error) {
	found, err := r.read(selectDataTables+`WHERE t.name = $1 ORDER BY k.position`, name)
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
	rows, err := r.pool.Query(context.Background(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/datatable: read: %w", err)
	}
	defer rows.Close()

	out := make([]*datamodel.DataTable, 0)
	for rows.Next() {
		t := &datamodel.DataTable{}
		var field string
		if err := rows.Scan(&t.Name, &t.DataModel, &t.Driver, &t.Credential, &t.Secret, &t.Environment, &t.Table, &t.CreatedAt, &t.UpdatedAt, &field); err != nil {
			return nil, fmt.Errorf("postgres/datatable: scan: %w", err)
		}
		if len(out) == 0 || out[len(out)-1].Name != t.Name {
			t.CreatedAt, t.UpdatedAt = t.CreatedAt.UTC(), t.UpdatedAt.UTC()
			out = append(out, t)
		}
		last := out[len(out)-1]
		last.Key = append(last.Key, field)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres/datatable: rows: %w", err)
	}
	return out, nil
}

// Save inserts the table or replaces the one with its name.
func (r *DataTableRepository) Save(table *datamodel.DataTable) error {
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Microsecond)
	var created time.Time
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO data_tables (name, data_model, driver, credential, secret, environment, table_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
			ON CONFLICT (name) DO UPDATE SET data_model = EXCLUDED.data_model, driver = EXCLUDED.driver, credential = EXCLUDED.credential,
				secret = EXCLUDED.secret, environment = EXCLUDED.environment, table_name = EXCLUDED.table_name, updated_at = EXCLUDED.updated_at
			RETURNING id, created_at
		`, table.Name, table.DataModel, table.Driver, table.Credential, table.Secret, table.Environment, table.Table, now).Scan(&id, &created); err != nil {
			return fmt.Errorf("postgres/datatable: upsert: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM data_table_keys WHERE data_table_id = $1`, id); err != nil {
			return fmt.Errorf("postgres/datatable: clear key: %w", err)
		}
		for position, field := range table.Key {
			if _, err := tx.Exec(ctx, `INSERT INTO data_table_keys (data_table_id, position, field) VALUES ($1, $2, $3)`, id, position, field); err != nil {
				return fmt.Errorf("postgres/datatable: insert key: %w", err)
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
	res, err := r.pool.Exec(context.Background(), `DELETE FROM data_tables WHERE name = $1`, name)
	if err != nil {
		return fmt.Errorf("postgres/datatable: delete: %w", err)
	}
	if res.RowsAffected() == 0 {
		return datamodel.ErrTableNotFound
	}
	return nil
}
