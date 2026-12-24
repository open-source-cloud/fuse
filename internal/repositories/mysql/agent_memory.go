package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/agents"
)

// Remember adds memories.
func (r *AgentRepository) Remember(ctx context.Context, key agents.MemoryKey, memories []agents.Memory) error {
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		for _, m := range memories {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO agent_memories (environment, schema_id, memory_id, event_id, author, occurred_at, content)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON DUPLICATE KEY UPDATE event_id = event_id
			`, key.Environment, key.SchemaID, key.ID, m.EventID, m.Author, m.At.UTC(), m.Text); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("mysql/agent: remember: %w", err)
	}
	return nil
}

// Recall returns the latest memories, newest first.
func (r *AgentRepository) Recall(ctx context.Context, key agents.MemoryKey, limit int) ([]agents.Memory, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT event_id, author, occurred_at, content
		FROM agent_memories
		WHERE environment = ? AND schema_id = ? AND memory_id = ?
		ORDER BY occurred_at DESC, id DESC
		LIMIT ?
	`, key.Environment, key.SchemaID, key.ID, limit)
	if err != nil {
		return nil, fmt.Errorf("mysql/agent: recall: %w", err)
	}
	defer func() { _ = rows.Close() }()
	found := make([]agents.Memory, 0)
	for rows.Next() {
		var m agents.Memory
		if err := rows.Scan(&m.EventID, &m.Author, &m.At, &m.Text); err != nil {
			return nil, fmt.Errorf("mysql/agent: scan memory: %w", err)
		}
		found = append(found, m)
	}
	return found, rows.Err()
}

// Forget deletes all memories of a key.
func (r *AgentRepository) Forget(ctx context.Context, key agents.MemoryKey) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM agent_memories WHERE environment = ? AND schema_id = ? AND memory_id = ?`,
		key.Environment, key.SchemaID, key.ID)
	if err != nil {
		return 0, fmt.Errorf("mysql/agent: forget: %w", err)
	}
	return res.RowsAffected()
}

// ForgetOlder deletes the memories from before the given time.
func (r *AgentRepository) ForgetOlder(ctx context.Context, before time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM agent_memories WHERE occurred_at < ?`, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("mysql/agent: forget old memories: %w", err)
	}
	return res.RowsAffected()
}
