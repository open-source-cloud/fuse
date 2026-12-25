package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/open-source-cloud/fuse/internal/agents"
)

// Remember adds memories.
func (r *AgentRepository) Remember(ctx context.Context, key agents.MemoryKey, memories []agents.Memory) error {
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		for _, m := range memories {
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_memories (environment, schema_id, memory_id, event_id, author, occurred_at, content)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				ON CONFLICT (event_id) DO NOTHING
			`, key.Environment, key.SchemaID, key.ID, m.EventID, m.Author, m.At.UTC(), m.Text); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("postgres/agent: remember: %w", err)
	}
	return nil
}

// Recall returns the latest memories, newest first.
func (r *AgentRepository) Recall(ctx context.Context, key agents.MemoryKey, limit int) ([]agents.Memory, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT event_id, author, occurred_at, content
		FROM agent_memories
		WHERE environment = $1 AND schema_id = $2 AND memory_id = $3
		ORDER BY occurred_at DESC, id DESC
		LIMIT $4
	`, key.Environment, key.SchemaID, key.ID, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres/agent: recall: %w", err)
	}
	defer rows.Close()
	found := make([]agents.Memory, 0)
	for rows.Next() {
		var m agents.Memory
		if err := rows.Scan(&m.EventID, &m.Author, &m.At, &m.Text); err != nil {
			return nil, fmt.Errorf("postgres/agent: scan memory: %w", err)
		}
		m.At = m.At.UTC()
		found = append(found, m)
	}
	return found, rows.Err()
}

// Forget deletes all memories of a key.
func (r *AgentRepository) Forget(ctx context.Context, key agents.MemoryKey) (int64, error) {
	res, err := r.pool.Exec(ctx, `DELETE FROM agent_memories WHERE environment = $1 AND schema_id = $2 AND memory_id = $3`,
		key.Environment, key.SchemaID, key.ID)
	if err != nil {
		return 0, fmt.Errorf("postgres/agent: forget: %w", err)
	}
	return res.RowsAffected(), nil
}

// ForgetOlder deletes the memories from before the given time.
func (r *AgentRepository) ForgetOlder(ctx context.Context, before time.Time) (int64, error) {
	res, err := r.pool.Exec(ctx, `DELETE FROM agent_memories WHERE occurred_at < $1`, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("postgres/agent: forget old memories: %w", err)
	}
	return res.RowsAffected(), nil
}
