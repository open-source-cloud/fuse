package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/idempotency"
)

// IdempotencyStore implements idempotency.Store backed by PostgreSQL.
// Provides cross-node deduplication for HA deployments.
type IdempotencyStore struct {
	pool *pgxpool.Pool
}

// NewIdempotencyStore creates a new PostgreSQL-backed idempotency store.
func NewIdempotencyStore(pool *pgxpool.Pool) idempotency.Store {
	return &IdempotencyStore{pool: pool}
}

// Check returns the workflow ID if the key has been seen and is not expired.
func (s *IdempotencyStore) Check(key string) (string, bool) {
	ctx := context.Background()
	var workflowID string
	err := s.pool.QueryRow(ctx, `
		SELECT workflow_id FROM idempotency_keys
		WHERE idempotency_key = $1 AND expires_at > NOW()
	`, key).Scan(&workflowID)
	if err != nil {
		return "", false
	}
	return workflowID, true
}

// Set records an idempotency key with its associated workflow ID and TTL.
// Uses INSERT ON CONFLICT to handle races between nodes.
func (s *IdempotencyStore) Set(key string, workflowID string, ttl time.Duration) error {
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO idempotency_keys (idempotency_key, workflow_id, expires_at)
		VALUES ($1, $2, NOW() + $3::INTERVAL)
		ON CONFLICT (idempotency_key) DO UPDATE
		SET workflow_id = EXCLUDED.workflow_id,
		    expires_at = EXCLUDED.expires_at
	`, key, workflowID, interval(ttl))
	if err != nil {
		return fmt.Errorf("postgres/idempotency: set: %w", err)
	}
	return nil
}

// Delete removes an idempotency key.
func (s *IdempotencyStore) Delete(key string) error {
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `
		DELETE FROM idempotency_keys WHERE idempotency_key = $1
	`, key)
	if err != nil {
		return fmt.Errorf("postgres/idempotency: delete: %w", err)
	}
	return nil
}

// CheckAndSet atomically checks if a key exists and sets it if not.
// Returns the existing workflow ID and true if the key was already present and not expired,
// or empty string and false if it was newly set. An expired key is taken over by the caller.
//
// The upsert locks the row, so of two callers at once the second waits for the first and then
// reads its workflow ID. DO NOTHING plus a SELECT would not see a row committed meanwhile.
func (s *IdempotencyStore) CheckAndSet(key string, workflowID string, ttl time.Duration) (string, bool) {
	var current string
	err := s.pool.QueryRow(context.Background(), `
		INSERT INTO idempotency_keys AS k (idempotency_key, workflow_id, expires_at)
		VALUES ($1, $2, NOW() + $3::INTERVAL)
		ON CONFLICT (idempotency_key) DO UPDATE
		SET workflow_id = CASE WHEN k.expires_at <= NOW() THEN EXCLUDED.workflow_id ELSE k.workflow_id END,
		    expires_at  = CASE WHEN k.expires_at <= NOW() THEN EXCLUDED.expires_at ELSE k.expires_at END
		RETURNING workflow_id
	`, key, workflowID, interval(ttl)).Scan(&current)
	if err != nil || current == workflowID {
		return "", false
	}
	return current, true
}

// DeleteExpired deletes up to limit expired keys and returns how many it deleted. It passes over a
// key that is being taken over.
func (s *IdempotencyStore) DeleteExpired(limit int) (int, error) {
	tag, err := s.pool.Exec(context.Background(), `
		DELETE FROM idempotency_keys WHERE id IN (
			SELECT id FROM idempotency_keys WHERE expires_at <= NOW()
			ORDER BY expires_at LIMIT $1 FOR UPDATE SKIP LOCKED
		)
	`, limit)
	if err != nil {
		return 0, fmt.Errorf("postgres/idempotency: delete expired: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

func interval(d time.Duration) string {
	return fmt.Sprintf("%d microseconds", d.Microseconds())
}
