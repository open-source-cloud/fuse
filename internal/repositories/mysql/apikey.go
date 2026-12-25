package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// APIKeyRepository is a MySQL-backed APIKeyRepository (ADR-0034). Scopes live in the
// api_key_scopes child table and the packages of a worker key in api_key_packages.
type APIKeyRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.APIKeyRepository = (*APIKeyRepository)(nil)

// NewAPIKeyRepository creates a new MySQL-backed APIKeyRepository.
func NewAPIKeyRepository(db *sql.DB) repositories.APIKeyRepository {
	return &APIKeyRepository{db: db}
}

const apiKeyColumns = `id, name, key_hash, created_at, last_used_at, expires_at, revoked_at` //nolint:gosec // G101 false positive: column list

// Save inserts a key or updates its name, scopes and expiry.
func (r *APIKeyRepository) Save(key *auth.APIKey) error {
	ctx := context.Background()
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO api_keys (id, name, key_hash, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?) AS new
			ON DUPLICATE KEY UPDATE
				name = new.name,
				expires_at = new.expires_at
		`, key.ID, key.Name, key.Hash, key.CreatedAt, key.ExpiresAt); err != nil {
			return fmt.Errorf("mysql/apikey: save %q: %w", key.ID, err)
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM api_key_scopes WHERE api_key_id = ?`, key.ID); err != nil {
			return fmt.Errorf("mysql/apikey: delete scopes %q: %w", key.ID, err)
		}
		for _, scope := range key.Scopes {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO api_key_scopes (api_key_id, scope) VALUES (?, ?)
				ON DUPLICATE KEY UPDATE scope = scope
			`, key.ID, string(scope)); err != nil {
				return fmt.Errorf("mysql/apikey: insert scope %q: %w", scope, err)
			}
		}
		return savePackages(ctx, tx, key)
	})
}

func savePackages(ctx context.Context, tx *sql.Tx, key *auth.APIKey) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM api_key_packages WHERE api_key_id = ?`, key.ID); err != nil {
		return fmt.Errorf("mysql/apikey: delete packages %q: %w", key.ID, err)
	}
	for _, packageID := range key.Packages {
		if _, err := tx.ExecContext(ctx, `INSERT INTO api_key_packages (api_key_id, package_id) VALUES (?, ?)`,
			key.ID, packageID); err != nil {
			return fmt.Errorf("mysql/apikey: insert package %q: %w", packageID, err)
		}
	}
	return nil
}

// FindByID returns the key with the given id.
func (r *APIKeyRepository) FindByID(id string) (*auth.APIKey, error) {
	ctx := context.Background()
	key, err := scanAPIKey(r.db.QueryRowContext(ctx,
		`SELECT `+apiKeyColumns+` FROM api_keys WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, repositories.ErrAPIKeyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mysql/apikey: find %q: %w", id, err)
	}

	scopes, err := r.loadScopes(ctx, id)
	if err != nil {
		return nil, err
	}
	key.Scopes = scopes[id]
	// Only the keys with this one scope have packages, so the others cost no query.
	if key.Allows(auth.ScopeWorker) && !key.Allows(auth.ScopeWrite) {
		packages, err := r.loadPackages(ctx, id)
		if err != nil {
			return nil, err
		}
		key.Packages = packages[id]
	}
	return key, nil
}

// FindAll returns every key, newest first.
func (r *APIKeyRepository) FindAll() ([]*auth.APIKey, error) {
	ctx := context.Background()
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+apiKeyColumns+` FROM api_keys ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("mysql/apikey: find all: %w", err)
	}
	defer func() { _ = rows.Close() }()

	keys := make([]*auth.APIKey, 0)
	for rows.Next() {
		key, scanErr := scanAPIKey(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("mysql/apikey: scan: %w", scanErr)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	scopes, err := r.loadScopes(ctx, "")
	if err != nil {
		return nil, err
	}
	packages, err := r.loadPackages(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		key.Packages = packages[key.ID]
		key.Scopes = scopes[key.ID]
		if key.Scopes == nil {
			key.Scopes = []auth.Scope{}
		}
	}
	return keys, nil
}

// loadScopes returns scopes grouped by key id, in rank order. An empty id loads all keys'
// scopes; a given id always gets a non-nil slice.
func (r *APIKeyRepository) loadScopes(ctx context.Context, id string) (map[string][]auth.Scope, error) {
	query := `SELECT api_key_id, scope FROM api_key_scopes ORDER BY api_key_id, scope`
	var args []any
	if id != "" {
		query = `SELECT api_key_id, scope FROM api_key_scopes WHERE api_key_id = ? ORDER BY scope`
		args = append(args, id)
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/apikey: load scopes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := map[string][]auth.Scope{}
	if id != "" {
		out[id] = []auth.Scope{}
	}
	for rows.Next() {
		var keyID, scope string
		if err := rows.Scan(&keyID, &scope); err != nil {
			return nil, fmt.Errorf("mysql/apikey: scan scope: %w", err)
		}
		out[keyID] = append(out[keyID], auth.Scope(scope))
	}
	return out, rows.Err()
}

// loadPackages returns packages grouped by key id. An empty id loads those of all keys.
func (r *APIKeyRepository) loadPackages(ctx context.Context, id string) (map[string][]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT api_key_id, package_id FROM api_key_packages WHERE ? = '' OR api_key_id = ? ORDER BY api_key_id, package_id
	`, id, id)
	if err != nil {
		return nil, fmt.Errorf("mysql/apikey: load packages: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string][]string)
	for rows.Next() {
		var keyID, packageID string
		if err := rows.Scan(&keyID, &packageID); err != nil {
			return nil, fmt.Errorf("mysql/apikey: scan package: %w", err)
		}
		out[keyID] = append(out[keyID], packageID)
	}
	return out, rows.Err()
}

// Revoke marks the key as revoked. Revoking an already revoked key keeps the first time.
func (r *APIKeyRepository) Revoke(id string, at time.Time) error {
	res, err := r.db.ExecContext(context.Background(),
		`UPDATE api_keys SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, at, id)
	if err != nil {
		return fmt.Errorf("mysql/apikey: revoke %q: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("mysql/apikey: revoke %q: %w", id, err)
	}
	if n == 0 {
		return repositories.ErrAPIKeyNotFound
	}
	return nil
}

// TouchLastUsed records when the key was last used.
func (r *APIKeyRepository) TouchLastUsed(id string, at time.Time) error {
	if _, err := r.db.ExecContext(context.Background(),
		`UPDATE api_keys SET last_used_at = ? WHERE id = ?`, at, id); err != nil {
		return fmt.Errorf("mysql/apikey: touch %q: %w", id, err)
	}
	return nil
}

func scanAPIKey(row rowScanner) (*auth.APIKey, error) {
	var key auth.APIKey
	if err := row.Scan(&key.ID, &key.Name, &key.Hash, &key.CreatedAt,
		&key.LastUsedAt, &key.ExpiresAt, &key.RevokedAt); err != nil {
		return nil, err
	}
	return &key, nil
}
