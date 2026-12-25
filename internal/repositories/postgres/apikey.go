package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// APIKeyRepository is a PostgreSQL-backed APIKeyRepository (ADR-0034).
type APIKeyRepository struct {
	pool *pgxpool.Pool
}

// compile-time assertion.
var _ repositories.APIKeyRepository = (*APIKeyRepository)(nil)

// NewAPIKeyRepository creates a new PostgreSQL-backed APIKeyRepository.
func NewAPIKeyRepository(pool *pgxpool.Pool) repositories.APIKeyRepository {
	return &APIKeyRepository{pool: pool}
}

//nolint:gosec // G101 false positive: a list of columns
const apiKeyColumns = `id, name, key_hash, scopes, created_at, last_used_at, expires_at, revoked_at,
	ARRAY(SELECT p.package_id FROM api_key_packages p WHERE p.api_key_id = api_keys.id ORDER BY p.package_id)`

// Save inserts a key or updates its name, scopes and expiry.
func (r *APIKeyRepository) Save(key *auth.APIKey) error {
	scopes := make([]string, len(key.Scopes))
	for i, s := range key.Scopes {
		scopes[i] = string(s)
	}
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
		INSERT INTO api_keys (id, name, key_hash, scopes, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (id) DO UPDATE SET
			name = EXCLUDED.name,
			scopes = EXCLUDED.scopes,
			expires_at = EXCLUDED.expires_at
	`, key.ID, key.Name, key.Hash, scopes, key.CreatedAt, key.ExpiresAt)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM api_key_packages WHERE api_key_id = $1`, key.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO api_key_packages (api_key_id, package_id) SELECT $1, unnest($2::text[])
		`, key.ID, key.Packages)
		return err
	})
	if err != nil {
		return fmt.Errorf("postgres/apikey: save %q: %w", key.ID, err)
	}
	return nil
}

// FindByID returns the key with the given id.
func (r *APIKeyRepository) FindByID(id string) (*auth.APIKey, error) {
	row := r.pool.QueryRow(context.Background(),
		`SELECT `+apiKeyColumns+` FROM api_keys WHERE id = $1`, id)
	key, err := scanAPIKey(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, repositories.ErrAPIKeyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("postgres/apikey: find %q: %w", id, err)
	}
	return key, nil
}

// FindAll returns every key, newest first.
func (r *APIKeyRepository) FindAll() ([]*auth.APIKey, error) {
	rows, err := r.pool.Query(context.Background(),
		`SELECT `+apiKeyColumns+` FROM api_keys ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("postgres/apikey: find all: %w", err)
	}
	defer rows.Close()

	keys := make([]*auth.APIKey, 0)
	for rows.Next() {
		key, scanErr := scanAPIKey(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("postgres/apikey: scan: %w", scanErr)
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// Revoke marks the key as revoked. Revoking an already revoked key keeps the first time.
func (r *APIKeyRepository) Revoke(id string, at time.Time) error {
	tag, err := r.pool.Exec(context.Background(),
		`UPDATE api_keys SET revoked_at = COALESCE(revoked_at, $2) WHERE id = $1`, id, at)
	if err != nil {
		return fmt.Errorf("postgres/apikey: revoke %q: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return repositories.ErrAPIKeyNotFound
	}
	return nil
}

// TouchLastUsed records when the key was last used.
func (r *APIKeyRepository) TouchLastUsed(id string, at time.Time) error {
	_, err := r.pool.Exec(context.Background(),
		`UPDATE api_keys SET last_used_at = $2 WHERE id = $1`, id, at)
	if err != nil {
		return fmt.Errorf("postgres/apikey: touch %q: %w", id, err)
	}
	return nil
}

func scanAPIKey(row pgx.Row) (*auth.APIKey, error) {
	var key auth.APIKey
	var scopes []string
	if err := row.Scan(&key.ID, &key.Name, &key.Hash, &scopes, &key.CreatedAt,
		&key.LastUsedAt, &key.ExpiresAt, &key.RevokedAt, &key.Packages); err != nil {
		return nil, err
	}
	key.Scopes = make([]auth.Scope, len(scopes))
	for i, s := range scopes {
		key.Scopes[i] = auth.Scope(s)
	}
	return &key, nil
}
