package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// SecretStore is an encrypted-at-rest secrets.ManagedSecretStore backed by MySQL.
// Values are AES-256-GCM encrypted on write and decrypted on read; the database column
// only ever holds ciphertext.
type SecretStore struct {
	db     *sql.DB
	cipher *secrets.Cipher
}

// compile-time assertion.
var _ secrets.ManagedSecretStore = (*SecretStore)(nil)

// NewSecretStore creates a MySQL-backed encrypted secret store.
func NewSecretStore(db *sql.DB, cipher *secrets.Cipher) *SecretStore {
	return &SecretStore{db: db, cipher: cipher}
}

// Resolve decrypts and returns the secret for (environment, name).
func (r *SecretStore) Resolve(ctx context.Context, scope secrets.Scope, name string) (secrets.SecretValue, error) {
	var enc []byte
	err := r.db.QueryRowContext(ctx,
		`SELECT encrypted_value FROM secrets WHERE environment = ? AND name = ?`,
		scope.Environment, name,
	).Scan(&enc)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return secrets.SecretValue{}, fmt.Errorf("%w: %q (environment %q)", secrets.ErrSecretNotFound, name, scope.Environment)
		}
		return secrets.SecretValue{}, fmt.Errorf("mysql/secrets: query: %w", err)
	}
	plaintext, err := r.cipher.Decrypt(enc)
	if err != nil {
		return secrets.SecretValue{}, fmt.Errorf("mysql/secrets: decrypt %q: %w", name, err)
	}
	return secrets.NewSecretValue(string(plaintext)), nil
}

// Set encrypts and upserts a secret value.
func (r *SecretStore) Set(ctx context.Context, scope secrets.Scope, name, value string) error {
	enc, err := r.cipher.Encrypt([]byte(value))
	if err != nil {
		return fmt.Errorf("mysql/secrets: encrypt %q: %w", name, err)
	}
	_, err = r.db.ExecContext(ctx, `
		INSERT INTO secrets (environment, name, encrypted_value, source, created_at, updated_at)
		VALUES (?, ?, ?, 'manual', NOW(6), NOW(6)) AS new
		ON DUPLICATE KEY UPDATE encrypted_value = new.encrypted_value, updated_at = NOW(6)
	`, scope.Environment, name, enc)
	if err != nil {
		return fmt.Errorf("mysql/secrets: upsert %q: %w", name, err)
	}
	return nil
}

// List returns the secret names in an environment, sorted.
func (r *SecretStore) List(ctx context.Context, environment string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT name FROM secrets WHERE environment = ? ORDER BY name`, environment)
	if err != nil {
		return nil, fmt.Errorf("mysql/secrets: list: %w", err)
	}
	defer func() { _ = rows.Close() }()

	names := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("mysql/secrets: scan: %w", err)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// Delete removes a secret.
func (r *SecretStore) Delete(ctx context.Context, scope secrets.Scope, name string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM secrets WHERE environment = ? AND name = ?`, scope.Environment, name); err != nil {
		return fmt.Errorf("mysql/secrets: delete %q: %w", name, err)
	}
	return nil
}
