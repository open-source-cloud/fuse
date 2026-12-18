package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// CredentialRepository is a MySQL-backed CredentialRepository (ADR-0031 Option B). It stores
// only credential metadata; field values live in the secrets table at cred/<id>/<field>.
// Field names live in the credential_fields child table.
type CredentialRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.CredentialRepository = (*CredentialRepository)(nil)

// NewCredentialRepository creates a new MySQL-backed CredentialRepository.
func NewCredentialRepository(db *sql.DB) repositories.CredentialRepository {
	return &CredentialRepository{db: db}
}

// FindByID retrieves a credential by id.
func (r *CredentialRepository) FindByID(id string) (*workflow.Credential, error) {
	ctx := context.Background()

	var credType, description string
	err := r.db.QueryRowContext(ctx,
		`SELECT type, description FROM credentials WHERE id = ?`, id,
	).Scan(&credType, &description)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, repositories.ErrCredentialNotFound
		}
		return nil, fmt.Errorf("mysql/credential: find by id: %w", err)
	}

	fields, err := r.loadFields(ctx, id)
	if err != nil {
		return nil, err
	}
	return workflow.NewCredential(id, credType, description, fields[id]), nil
}

// FindAll retrieves all credentials sorted by id.
func (r *CredentialRepository) FindAll() ([]*workflow.Credential, error) {
	ctx := context.Background()

	rows, err := r.db.QueryContext(ctx, `SELECT id, type, description FROM credentials ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("mysql/credential: find all: %w", err)
	}
	defer func() { _ = rows.Close() }()

	creds := make([]*workflow.Credential, 0)
	for rows.Next() {
		var id, credType, description string
		if err := rows.Scan(&id, &credType, &description); err != nil {
			return nil, fmt.Errorf("mysql/credential: scan row: %w", err)
		}
		creds = append(creds, workflow.NewCredential(id, credType, description, nil))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	fields, err := r.loadFields(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, c := range creds {
		c.Fields = fields[c.ID]
		if c.Fields == nil {
			c.Fields = []string{}
		}
	}
	return creds, nil
}

// loadFields returns field names grouped by credential id, sorted by name. An empty id loads all.
// Every credential gets a non-nil slice, matching the PostgreSQL repository's empty array.
func (r *CredentialRepository) loadFields(ctx context.Context, id string) (map[string][]string, error) {
	query := `SELECT credential_id, field_name FROM credential_fields ORDER BY credential_id, field_name`
	var args []any
	if id != "" {
		query = `SELECT credential_id, field_name FROM credential_fields WHERE credential_id = ? ORDER BY field_name`
		args = append(args, id)
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/credential: load fields: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := map[string][]string{}
	if id != "" {
		out[id] = []string{}
	}
	for rows.Next() {
		var credID, field string
		if err := rows.Scan(&credID, &field); err != nil {
			return nil, fmt.Errorf("mysql/credential: scan field: %w", err)
		}
		out[credID] = append(out[credID], field)
	}
	return out, rows.Err()
}

// Save upserts a credential's metadata and replaces its field names.
func (r *CredentialRepository) Save(cred *workflow.Credential) error {
	ctx := context.Background()

	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		var err error

		_, err = tx.ExecContext(ctx, `
			INSERT INTO credentials (id, type, description, created_at, updated_at)
			VALUES (?, ?, ?, NOW(6), NOW(6)) AS new
			ON DUPLICATE KEY UPDATE
				type = new.type,
				description = new.description,
				updated_at = NOW(6)
		`, cred.ID, cred.Type, cred.Description)
		if err != nil {
			return fmt.Errorf("mysql/credential: upsert %q: %w", cred.ID, err)
		}

		if _, err = tx.ExecContext(ctx, `DELETE FROM credential_fields WHERE credential_id = ?`, cred.ID); err != nil {
			return fmt.Errorf("mysql/credential: delete fields %q: %w", cred.ID, err)
		}
		for _, field := range cred.Fields {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO credential_fields (credential_id, field_name) VALUES (?, ?)
				ON DUPLICATE KEY UPDATE field_name = field_name
			`, cred.ID, field)
			if err != nil {
				return fmt.Errorf("mysql/credential: insert field %q: %w", field, err)
			}
		}

		return nil
	})
}

// Delete removes a credential's metadata by id; its field names cascade.
func (r *CredentialRepository) Delete(id string) error {
	ctx := context.Background()
	if _, err := r.db.ExecContext(ctx, `DELETE FROM credentials WHERE id = ?`, id); err != nil {
		return fmt.Errorf("mysql/credential: delete %q: %w", id, err)
	}
	return nil
}
