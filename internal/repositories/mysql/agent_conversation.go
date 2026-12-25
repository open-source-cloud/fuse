package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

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
	_, err = r.db.ExecContext(ctx, `
		INSERT INTO agent_turns (agent_session_id, workflow_id, exec_id, message, started_at)
		SELECT id, ?, ?, ?, ? FROM agent_sessions WHERE `+agentSessionByKey,
		turn.Run.WorkflowID.String(), turn.Run.ExecID.String(), turn.Message, turn.StartedAt.UTC(), key.App, key.User, key.ID)
	if err != nil && !isDuplicateEntry(err) {
		return fmt.Errorf("mysql/agent: start turn: %w", err)
	}
	return nil
}

// EndTurn closes the turn of a run and adds its events to the conversation.
func (r *AgentRepository) EndTurn(ctx context.Context, run agents.RunKey, at time.Time, events []agents.Event) error {
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		var turnID, sessionID, last int64
		err := tx.QueryRowContext(ctx, `
			SELECT t.id, s.id, s.last_sequence
			FROM agent_turns t JOIN agent_sessions s ON s.id = t.agent_session_id
			WHERE t.workflow_id = ? AND t.exec_id = ? AND t.ended_at IS NULL
			FOR UPDATE
		`, run.WorkflowID.String(), run.ExecID.String()).Scan(&turnID, &sessionID, &last)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // ended before, or the conversation was deleted
		}
		if err != nil {
			return err
		}
		for _, e := range events {
			last++
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO agent_session_events (agent_session_id, sequence, event_id, invocation_id, author, occurred_at, payload)
				VALUES (?, ?, ?, ?, ?, ?, ?)
			`, sessionID, last, e.ID, e.InvocationID, e.Author, e.OccurredAt.UTC(), e.Payload); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET last_sequence = ?, updated_at = ? WHERE id = ?`, last, at.UTC(), sessionID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE agent_turns SET ended_at = ? WHERE id = ?`, at.UTC(), turnID)
		return err
	})
	if err != nil {
		return fmt.Errorf("mysql/agent: end turn: %w", err)
	}
	return nil
}

// DropTurns closes the open turns of a workflow.
func (r *AgentRepository) DropTurns(ctx context.Context, id workflow.ID, at time.Time) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE agent_turns SET ended_at = ? WHERE workflow_id = ? AND ended_at IS NULL`,
		at.UTC(), id.String()); err != nil {
		return fmt.Errorf("mysql/agent: drop turns: %w", err)
	}
	return nil
}

// Turns returns the turns of a conversation, oldest first.
func (r *AgentRepository) Turns(ctx context.Context, conversation agents.SessionKey, filter agents.TurnFilter) ([]agents.Turn, error) {
	query := `
		SELECT t.workflow_id, t.exec_id, t.message, t.started_at, t.ended_at
		FROM agent_turns t JOIN agent_sessions s ON s.id = t.agent_session_id
		WHERE s.app_name = ? AND s.user_id = ? AND s.session_id = ?`
	args := []any{conversation.App, conversation.User, conversation.ID}
	if filter.WorkflowID != "" {
		query += ` AND t.workflow_id = ?`
		args = append(args, filter.WorkflowID.String())
	}
	if filter.OpenOnly {
		query += ` AND t.ended_at IS NULL`
	}
	rows, err := r.db.QueryContext(ctx, query+` ORDER BY t.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/agent: turns: %w", err)
	}
	defer func() { _ = rows.Close() }()
	found := make([]agents.Turn, 0)
	for rows.Next() {
		t := agents.Turn{Conversation: conversation}
		var workflowID, execID string
		if err := rows.Scan(&workflowID, &execID, &t.Message, &t.StartedAt, &t.EndedAt); err != nil {
			return nil, fmt.Errorf("mysql/agent: scan turn: %w", err)
		}
		t.Run = agents.RunKey{WorkflowID: workflow.ID(workflowID), ExecID: workflow.ExecID(execID)}
		found = append(found, t)
	}
	return found, rows.Err()
}

// DeleteIdleConversations deletes the conversations nobody used since the given time.
func (r *AgentRepository) DeleteIdleConversations(ctx context.Context, before time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM agent_sessions
		WHERE app_name = ? AND updated_at < ? AND NOT EXISTS (
			SELECT 1 FROM agent_turns t WHERE t.agent_session_id = agent_sessions.id AND t.ended_at IS NULL)
	`, agents.ConversationApp, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("mysql/agent: delete idle conversations: %w", err)
	}
	return res.RowsAffected()
}
