package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/idempotency"
)

// IdempotencyStore implements idempotency.Store backed by MySQL.
// Provides cross-node deduplication for HA deployments.
type IdempotencyStore struct {
	db *sql.DB
}

// NewIdempotencyStore creates a new MySQL-backed idempotency store.
func NewIdempotencyStore(db *sql.DB) idempotency.Store {
	return &IdempotencyStore{db: db}
}

// Check returns the workflow ID if the key has been seen and is not expired.
func (s *IdempotencyStore) Check(key string) (string, bool) {
	ctx := context.Background()
	var workflowID string
	err := s.db.QueryRowContext(ctx, `
		SELECT workflow_id FROM idempotency_keys
		WHERE idempotency_key = ? AND expires_at > NOW(6)
	`, key).Scan(&workflowID)
	if err != nil {
		return "", false
	}
	return workflowID, true
}

// Set records an idempotency key with its associated workflow ID and TTL.
func (s *IdempotencyStore) Set(key string, workflowID string, ttl time.Duration) error {
	ctx := context.Background()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO idempotency_keys (idempotency_key, workflow_id, expires_at)
		VALUES (?, ?, NOW(6) + INTERVAL ? MICROSECOND) AS new
		ON DUPLICATE KEY UPDATE
			workflow_id = new.workflow_id,
			expires_at = new.expires_at
	`, key, workflowID, ttl.Microseconds())
	if err != nil {
		return fmt.Errorf("mysql/idempotency: set: %w", err)
	}
	return nil
}

// Delete removes an idempotency key.
func (s *IdempotencyStore) Delete(key string) error {
	ctx := context.Background()
	_, err := s.db.ExecContext(ctx, `DELETE FROM idempotency_keys WHERE idempotency_key = ?`, key)
	if err != nil {
		return fmt.Errorf("mysql/idempotency: delete: %w", err)
	}
	return nil
}

// CheckAndSet atomically checks if a key exists and sets it if not.
// Returns the existing workflow ID and true if the key was already present and not expired,
// or empty string and false if it was newly set. An expired key is taken over by the caller.
func (s *IdempotencyStore) CheckAndSet(key string, workflowID string, ttl time.Duration) (string, bool) {
	ctx := context.Background()

	var current string
	err := withTx(ctx, s.db, func(tx *sql.Tx) error {
		// Assignments run left to right, so expires_at is still the old value when workflow_id is set.
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO idempotency_keys (idempotency_key, workflow_id, expires_at)
			VALUES (?, ?, NOW(6) + INTERVAL ? MICROSECOND) AS new
			ON DUPLICATE KEY UPDATE
				workflow_id = IF(idempotency_keys.expires_at <= NOW(6), new.workflow_id, idempotency_keys.workflow_id),
				expires_at = IF(idempotency_keys.expires_at <= NOW(6), new.expires_at, idempotency_keys.expires_at)
		`, key, workflowID, ttl.Microseconds()); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx,
			`SELECT workflow_id FROM idempotency_keys WHERE idempotency_key = ?`, key,
		).Scan(&current)
	})
	if err != nil {
		return "", false
	}

	if current == workflowID {
		return "", false
	}
	return current, true
}

// DeleteExpired deletes up to limit expired keys and returns how many it found. The rows are found
// without locks and deleted by id, so a trigger that saves a new key does not wait for a range.
func (s *IdempotencyStore) DeleteExpired(limit int) (int, error) {
	ctx := context.Background()
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM idempotency_keys WHERE expires_at <= NOW(6) ORDER BY expires_at LIMIT ?
	`, limit)
	if err != nil {
		return 0, fmt.Errorf("mysql/idempotency: find expired: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []any
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return 0, fmt.Errorf("mysql/idempotency: find expired: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("mysql/idempotency: find expired: %w", err)
	}
	if len(ids) == 0 {
		return 0, nil
	}

	// expires_at is checked again, because a key may have been taken over since.
	err = withTx(ctx, s.db, func(tx *sql.Tx) error {
		//nolint:gosec // only "?" placeholders are concatenated; values are bound as args
		_, err := tx.ExecContext(ctx, `
			DELETE FROM idempotency_keys
			WHERE id IN (`+inPlaceholders(len(ids))+`) AND expires_at <= NOW(6)
		`, ids...)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("mysql/idempotency: delete expired: %w", err)
	}
	return len(ids), nil
}
