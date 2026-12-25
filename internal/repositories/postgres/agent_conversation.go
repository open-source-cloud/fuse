package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// StartTurn opens a turn, and creates the conversation with its first one.
func (r *AgentRepository) StartTurn(ctx context.Context, turn agents.Turn) error {
	key := turn.Conversation
	err := r.CreateSession(ctx, agents.Session{Key: key, UpdatedAt: turn.StartedAt})
	if err != nil && !errors.Is(err, agents.ErrSessionExists) {
		return err
	}
	_, err = r.pool.Exec(ctx, `
		INSERT INTO agent_turns (agent_session_id, workflow_id, exec_id, message, started_at)
		SELECT id, $4, $5, $6, $7 FROM agent_sessions WHERE `+agentSessionByKey+`
		ON CONFLICT (workflow_id, exec_id) DO NOTHING
	`, key.App, key.User, key.ID, turn.Run.WorkflowID.String(), turn.Run.ExecID.String(), turn.Message, turn.StartedAt.UTC())
	if err != nil {
		return fmt.Errorf("postgres/agent: start turn: %w", err)
	}
	return nil
}

// EndTurn closes the turn of a run and adds its events to the conversation.
func (r *AgentRepository) EndTurn(ctx context.Context, run agents.RunKey, at time.Time, events []agents.Event) error {
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var turnID, sessionID, last int64
		err := tx.QueryRow(ctx, `
			SELECT t.id, s.id, s.last_sequence
			FROM agent_turns t JOIN agent_sessions s ON s.id = t.agent_session_id
			WHERE t.workflow_id = $1 AND t.exec_id = $2 AND t.ended_at IS NULL
			FOR UPDATE
		`, run.WorkflowID.String(), run.ExecID.String()).Scan(&turnID, &sessionID, &last)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // ended before, or the conversation was deleted
		}
		if err != nil {
			return err
		}
		for _, e := range events {
			last++
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_session_events (agent_session_id, sequence, event_id, invocation_id, author, occurred_at, payload)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
			`, sessionID, last, e.ID, e.InvocationID, e.Author, e.OccurredAt.UTC(), e.Payload); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_sessions SET last_sequence = $1, updated_at = $2 WHERE id = $3`, last, at.UTC(), sessionID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE agent_turns SET ended_at = $1 WHERE id = $2`, at.UTC(), turnID)
		return err
	})
	if err != nil {
		return fmt.Errorf("postgres/agent: end turn: %w", err)
	}
	return nil
}

// DropTurns closes the open turns of a workflow.
func (r *AgentRepository) DropTurns(ctx context.Context, id workflow.ID, at time.Time) error {
	if _, err := r.pool.Exec(ctx, `UPDATE agent_turns SET ended_at = $1 WHERE workflow_id = $2 AND ended_at IS NULL`,
		at.UTC(), id.String()); err != nil {
		return fmt.Errorf("postgres/agent: drop turns: %w", err)
	}
	return nil
}

// Turns returns the turns of a conversation, oldest first.
func (r *AgentRepository) Turns(ctx context.Context, conversation agents.SessionKey, filter agents.TurnFilter) ([]agents.Turn, error) {
	query := `
		SELECT t.workflow_id, t.exec_id, t.message, t.started_at, t.ended_at
		FROM agent_turns t JOIN agent_sessions s ON s.id = t.agent_session_id
		WHERE s.app_name = $1 AND s.user_id = $2 AND s.session_id = $3`
	args := []any{conversation.App, conversation.User, conversation.ID}
	if filter.WorkflowID != "" {
		query += ` AND t.workflow_id = $4`
		args = append(args, filter.WorkflowID.String())
	}
	if filter.OpenOnly {
		query += ` AND t.ended_at IS NULL`
	}
	rows, err := r.pool.Query(ctx, query+` ORDER BY t.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/agent: turns: %w", err)
	}
	defer rows.Close()
	found := make([]agents.Turn, 0)
	for rows.Next() {
		t := agents.Turn{Conversation: conversation}
		var workflowID, execID string
		if err := rows.Scan(&workflowID, &execID, &t.Message, &t.StartedAt, &t.EndedAt); err != nil {
			return nil, fmt.Errorf("postgres/agent: scan turn: %w", err)
		}
		t.StartedAt = t.StartedAt.UTC()
		if t.EndedAt != nil {
			at := t.EndedAt.UTC()
			t.EndedAt = &at
		}
		t.Run = agents.RunKey{WorkflowID: workflow.ID(workflowID), ExecID: workflow.ExecID(execID)}
		found = append(found, t)
	}
	return found, rows.Err()
}

// DeleteIdleConversations deletes the conversations nobody used since the given time.
func (r *AgentRepository) DeleteIdleConversations(ctx context.Context, before time.Time) (int64, error) {
	res, err := r.pool.Exec(ctx, `
		DELETE FROM agent_sessions
		WHERE app_name = $1 AND updated_at < $2 AND NOT EXISTS (
			SELECT 1 FROM agent_turns t WHERE t.agent_session_id = agent_sessions.id AND t.ended_at IS NULL)
	`, agents.ConversationApp, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("postgres/agent: delete idle conversations: %w", err)
	}
	return res.RowsAffected(), nil
}
