package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// AgentRepository is a PostgreSQL-backed AgentRepository (ADR-0070).
type AgentRepository struct {
	pool *pgxpool.Pool
}

// compile-time assertion.
var _ repositories.AgentRepository = (*AgentRepository)(nil)

// NewAgentRepository creates a new PostgreSQL-backed AgentRepository.
func NewAgentRepository(pool *pgxpool.Pool) *AgentRepository {
	return &AgentRepository{pool: pool}
}

const (
	agentSessionColumns = `id, app_name, user_id, session_id, COALESCE(workflow_id, ''), last_sequence, updated_at`
	agentSessionByKey   = `app_name = $1 AND user_id = $2 AND session_id = $3`
)

// CreateSession stores a session with its state.
func (r *AgentRepository) CreateSession(ctx context.Context, s agents.Session) error {
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO agent_sessions (app_name, user_id, session_id, workflow_id, updated_at)
			VALUES ($1, $2, $3, NULLIF($4, ''), $5)
			RETURNING id
		`, s.Key.App, s.Key.User, s.Key.ID, s.WorkflowID.String(), s.UpdatedAt.UTC()).Scan(&id); err != nil {
			return err
		}
		return saveAgentState(ctx, tx, id, s.Key, s.State)
	})
	if isUniqueViolation(err) {
		return agents.ErrSessionExists
	}
	if err != nil {
		return fmt.Errorf("postgres/agent: create session: %w", err)
	}
	return nil
}

// FindSession returns a session with the state it shares.
func (r *AgentRepository) FindSession(ctx context.Context, key agents.SessionKey) (*agents.Session, error) {
	found, err := r.findSessions(ctx, agentSessionByKey, key.App, key.User, key.ID)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, agents.ErrSessionNotFound
	}
	return found[0], nil
}

// ListSessions returns the sessions of an app or of one user, the most recently updated last.
func (r *AgentRepository) ListSessions(ctx context.Context, app, user string) ([]*agents.Session, error) {
	return r.findSessions(ctx, `app_name = $1 AND ($2 = '' OR user_id = $2)`, app, user)
}

// DeleteSession removes a session. Its events and state cascade.
func (r *AgentRepository) DeleteSession(ctx context.Context, key agents.SessionKey) error {
	if _, err := r.pool.Exec(ctx, `DELETE FROM agent_sessions WHERE `+agentSessionByKey, key.App, key.User, key.ID); err != nil {
		return fmt.Errorf("postgres/agent: delete session: %w", err)
	}
	return nil
}

// Events returns the events of a session, oldest first.
func (r *AgentRepository) Events(ctx context.Context, key agents.SessionKey, filter agents.EventFilter) ([]agents.Event, error) {
	query := `
		SELECT * FROM (
		SELECT e.sequence, e.event_id, e.invocation_id, e.author, e.occurred_at, e.payload
		FROM agent_session_events e
		JOIN agent_sessions s ON s.id = e.agent_session_id
		WHERE s.app_name = $1 AND s.user_id = $2 AND s.session_id = $3`
	args := []any{key.App, key.User, key.ID}
	if !filter.After.IsZero() {
		args = append(args, filter.After.UTC())
		query += fmt.Sprintf(` AND e.occurred_at >= $%d`, len(args))
	}
	if filter.AfterSequence > 0 {
		args = append(args, filter.AfterSequence)
		query += fmt.Sprintf(` AND e.sequence > $%d`, len(args))
	}
	query += ` ORDER BY e.sequence DESC`
	if filter.Last > 0 {
		args = append(args, filter.Last)
		query += fmt.Sprintf(` LIMIT $%d`, len(args))
	}
	query += `) latest ORDER BY sequence`
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/agent: events: %w", err)
	}
	defer rows.Close()
	found := make([]agents.Event, 0)
	for rows.Next() {
		var e agents.Event
		if err := rows.Scan(&e.Sequence, &e.ID, &e.InvocationID, &e.Author, &e.OccurredAt, &e.Payload); err != nil {
			return nil, fmt.Errorf("postgres/agent: scan event: %w", err)
		}
		e.OccurredAt = e.OccurredAt.UTC()
		found = append(found, e)
	}
	return found, rows.Err()
}

// AppendEvent stores the next event of a session and changes state values.
func (r *AgentRepository) AppendEvent(ctx context.Context, key agents.SessionKey, e agents.Event, state []agents.StateValue) error {
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var id, last int64
		// The row lock makes a second executor wait here and then see the new number.
		err := tx.QueryRow(ctx, `SELECT id, last_sequence FROM agent_sessions WHERE `+agentSessionByKey+` FOR UPDATE`,
			key.App, key.User, key.ID).Scan(&id, &last)
		if errors.Is(err, pgx.ErrNoRows) {
			return agents.ErrSessionNotFound
		}
		if err != nil {
			return err
		}
		if last != e.Sequence-1 {
			return agents.ErrConflict
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO agent_session_events (agent_session_id, sequence, event_id, invocation_id, author, occurred_at, payload)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
		`, id, e.Sequence, e.ID, e.InvocationID, e.Author, e.OccurredAt.UTC(), e.Payload); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_sessions SET last_sequence = $1, updated_at = $2 WHERE id = $3`,
			e.Sequence, e.OccurredAt.UTC(), id); err != nil {
			return err
		}
		return saveAgentState(ctx, tx, id, key, state)
	})
	if err != nil {
		return fmt.Errorf("postgres/agent: append event: %w", err)
	}
	return nil
}

// StartRun stores a run, or returns the stored one.
func (r *AgentRepository) StartRun(ctx context.Context, key agents.RunKey, at time.Time) (*agents.Run, error) {
	if _, err := r.pool.Exec(ctx, `
		INSERT INTO agent_runs (workflow_id, exec_id, started_at) VALUES ($1, $2, $3)
		ON CONFLICT (workflow_id, exec_id) DO NOTHING
	`, key.WorkflowID.String(), key.ExecID.String(), at.UTC()); err != nil {
		return nil, fmt.Errorf("postgres/agent: start run: %w", err)
	}
	run := agents.Run{Key: key}
	var workedMS int64
	if err := r.pool.QueryRow(ctx, `
		SELECT started_at, prompt_tokens, completion_tokens, total_tokens, worked_ms
		FROM agent_runs WHERE workflow_id = $1 AND exec_id = $2
	`, key.WorkflowID.String(), key.ExecID.String()).Scan(
		&run.StartedAt, &run.Usage.PromptTokens, &run.Usage.CompletionTokens, &run.Usage.TotalTokens, &workedMS,
	); err != nil {
		return nil, fmt.Errorf("postgres/agent: load run: %w", err)
	}
	run.StartedAt = run.StartedAt.UTC()
	run.Worked = time.Duration(workedMS) * time.Millisecond
	return &run, nil
}

// AddUsage adds tokens and working time to a run.
func (r *AgentRepository) AddUsage(ctx context.Context, key agents.RunKey, usage llm.Usage, worked time.Duration) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		id, err := agentRunID(ctx, tx, key)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agent_runs SET prompt_tokens = prompt_tokens + $1, completion_tokens = completion_tokens + $2,
				total_tokens = total_tokens + $3, worked_ms = worked_ms + $4
			WHERE id = $5
		`, usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, worked.Milliseconds(), id); err != nil {
			return fmt.Errorf("postgres/agent: add usage: %w", err)
		}
		return nil
	})
}

// StartCall stores a call as running.
func (r *AgentRepository) StartCall(ctx context.Context, call agents.ToolCall) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		_, err := insertToolCall(ctx, tx, call)
		return err
	})
}

func insertToolCall(ctx context.Context, tx pgx.Tx, call agents.ToolCall) (int64, error) {
	runID, err := agentRunID(ctx, tx, call.Run)
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO agent_tool_calls (agent_run_id, turn, call_id, tool, fingerprint, started_at, error)
		VALUES ($1, $2, $3, $4, $5, $6, '') RETURNING id
	`, runID, call.Turn, call.CallID, call.Tool, call.Fingerprint, call.StartedAt.UTC()).Scan(&id)
	if isUniqueViolation(err) {
		return 0, agents.ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("postgres/agent: start call: %w", err)
	}
	return id, nil
}

// StartWait stores a slow call as running together with its wait.
func (r *AgentRepository) StartWait(ctx context.Context, w agents.Wait) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		callID, err := insertToolCall(ctx, tx, w.Call)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO agent_tool_waits (agent_tool_call_id, exec_id, function_id, state, restartable, reference, wake_at, input, bound_input)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		`, callID, w.ExecID.String(), w.FunctionID, string(w.State), w.Restartable, w.Reference, w.WakeAt, w.Input, w.Bound); err != nil {
			return fmt.Errorf("postgres/agent: start wait: %w", err)
		}
		return nil
	})
}

// SetWaitState changes how far the engine got with a wait.
func (r *AgentRepository) SetWaitState(ctx context.Context, execID workflow.ExecID, state agents.WaitState) error {
	if _, err := r.pool.Exec(ctx, `UPDATE agent_tool_waits SET state = $1 WHERE exec_id = $2`, string(state), execID.String()); err != nil {
		return fmt.Errorf("postgres/agent: set wait state: %w", err)
	}
	return nil
}

const agentWaitQuery = `
	SELECT r.exec_id, c.turn, c.call_id, c.tool, c.fingerprint, c.started_at,
		w.exec_id, w.function_id, w.state, w.restartable, w.reference, w.wake_at, w.input, w.bound_input
	FROM agent_tool_waits w
	JOIN agent_tool_calls c ON c.id = w.agent_tool_call_id
	JOIN agent_runs r ON r.id = c.agent_run_id
	WHERE c.status = 'running' AND r.workflow_id = $1`

// Waits returns the open waits of a run in the order the model asked for them.
func (r *AgentRepository) Waits(ctx context.Context, key agents.RunKey) ([]agents.Wait, error) {
	return r.findWaits(ctx, key.WorkflowID, agentWaitQuery+` AND r.exec_id = $2 ORDER BY c.id`, key.ExecID.String())
}

// FindWait returns the open wait of a workflow with the given execution id.
func (r *AgentRepository) FindWait(ctx context.Context, id workflow.ID, execID workflow.ExecID) (*agents.Wait, error) {
	found, err := r.findWaits(ctx, id, agentWaitQuery+` AND w.exec_id = $2`, execID.String())
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, agents.ErrWaitNotFound
	}
	return &found[0], nil
}

func (r *AgentRepository) findWaits(ctx context.Context, id workflow.ID, query, execID string) ([]agents.Wait, error) {
	rows, err := r.pool.Query(ctx, query, id.String(), execID)
	if err != nil {
		return nil, fmt.Errorf("postgres/agent: waits: %w", err)
	}
	defer rows.Close()
	var found []agents.Wait
	for rows.Next() {
		var w agents.Wait
		var runExec, execID, state string
		if err := rows.Scan(&runExec, &w.Call.Turn, &w.Call.CallID, &w.Call.Tool, &w.Call.Fingerprint, &w.Call.StartedAt,
			&execID, &w.FunctionID, &state, &w.Restartable, &w.Reference, &w.WakeAt, &w.Input, &w.Bound); err != nil {
			return nil, fmt.Errorf("postgres/agent: scan wait: %w", err)
		}
		w.Call.Run = agents.RunKey{WorkflowID: id, ExecID: workflow.ExecID(runExec)}
		w.Call.Status, w.State, w.ExecID = agents.CallRunning, agents.WaitState(state), workflow.ExecID(execID)
		w.Call.StartedAt = w.Call.StartedAt.UTC()
		if w.WakeAt != nil {
			at := w.WakeAt.UTC()
			w.WakeAt = &at
		}
		found = append(found, w)
	}
	return found, rows.Err()
}

// FinishCall stores the outcome of a running call.
func (r *AgentRepository) FinishCall(ctx context.Context, call agents.ToolCall) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE agent_tool_calls c SET status = $1, finished_at = $2, result = $3, error = $4
		FROM agent_runs r
		WHERE r.id = c.agent_run_id AND r.workflow_id = $5 AND r.exec_id = $6 AND c.turn = $7 AND c.call_id = $8 AND c.status = 'running'
	`, string(call.Status), call.FinishedAt, call.Result, call.Error,
		call.Run.WorkflowID.String(), call.Run.ExecID.String(), call.Turn, call.CallID)
	if err != nil {
		return fmt.Errorf("postgres/agent: finish call: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return agents.ErrConflict
	}
	return nil
}

// Calls returns the tool calls of a run in the order they started.
func (r *AgentRepository) Calls(ctx context.Context, key agents.RunKey) ([]agents.ToolCall, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT c.turn, c.call_id, c.tool, c.fingerprint, c.status, c.started_at, c.finished_at, c.result, c.error
		FROM agent_tool_calls c JOIN agent_runs r ON r.id = c.agent_run_id
		WHERE r.workflow_id = $1 AND r.exec_id = $2
		ORDER BY c.id
	`, key.WorkflowID.String(), key.ExecID.String())
	if err != nil {
		return nil, fmt.Errorf("postgres/agent: calls: %w", err)
	}
	defer rows.Close()
	found := make([]agents.ToolCall, 0)
	for rows.Next() {
		call := agents.ToolCall{Run: key}
		var status string
		if err := rows.Scan(&call.Turn, &call.CallID, &call.Tool, &call.Fingerprint, &status,
			&call.StartedAt, &call.FinishedAt, &call.Result, &call.Error); err != nil {
			return nil, fmt.Errorf("postgres/agent: scan call: %w", err)
		}
		call.Status, call.StartedAt = agents.CallStatus(status), call.StartedAt.UTC()
		if call.FinishedAt != nil {
			*call.FinishedAt = call.FinishedAt.UTC()
		}
		found = append(found, call)
	}
	return found, rows.Err()
}

func agentRunID(ctx context.Context, tx pgx.Tx, key agents.RunKey) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM agent_runs WHERE workflow_id = $1 AND exec_id = $2`,
		key.WorkflowID.String(), key.ExecID.String()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, agents.ErrRunNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("postgres/agent: find run: %w", err)
	}
	return id, nil
}

// findSessions loads sessions with their state.
func (r *AgentRepository) findSessions(ctx context.Context, where string, args ...any) ([]*agents.Session, error) {
	//nolint:gosec // only fixed SQL is concatenated; values are bound as args
	rows, err := r.pool.Query(ctx, `SELECT `+agentSessionColumns+` FROM agent_sessions WHERE `+where+
		` ORDER BY updated_at, user_id, session_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/agent: find sessions: %w", err)
	}
	defer rows.Close()
	found, ids := make([]*agents.Session, 0), make([]int64, 0)
	for rows.Next() {
		var (
			s          agents.Session
			id         int64
			workflowID string
		)
		if err := rows.Scan(&id, &s.Key.App, &s.Key.User, &s.Key.ID, &workflowID, &s.LastSequence, &s.UpdatedAt); err != nil {
			return nil, fmt.Errorf("postgres/agent: scan session: %w", err)
		}
		s.WorkflowID, s.UpdatedAt = workflow.ID(workflowID), s.UpdatedAt.UTC()
		found, ids = append(found, &s), append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres/agent: find sessions: %w", err)
	}
	for i, s := range found {
		if s.State, err = r.loadState(ctx, ids[i], s.Key); err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (r *AgentRepository) loadState(ctx context.Context, id int64, key agents.SessionKey) ([]agents.StateValue, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT 'session', name, value FROM agent_session_state WHERE agent_session_id = $1
		UNION ALL
		SELECT CASE WHEN user_id = '' THEN 'app' ELSE 'user' END, name, value FROM agent_shared_state
		WHERE app_name = $2 AND user_id IN ('', $3)
	`, id, key.App, key.User)
	if err != nil {
		return nil, fmt.Errorf("postgres/agent: load state: %w", err)
	}
	defer rows.Close()
	var state []agents.StateValue
	for rows.Next() {
		var (
			v     agents.StateValue
			scope string
		)
		if err := rows.Scan(&scope, &v.Name, &v.Value); err != nil {
			return nil, fmt.Errorf("postgres/agent: scan state: %w", err)
		}
		v.Scope = agents.StateScope(scope)
		state = append(state, v)
	}
	return state, rows.Err()
}

func saveAgentState(ctx context.Context, tx pgx.Tx, id int64, key agents.SessionKey, state []agents.StateValue) error {
	for _, v := range state {
		var err error
		switch v.Scope {
		case agents.ScopeSession:
			_, err = tx.Exec(ctx, `
				INSERT INTO agent_session_state (agent_session_id, name, value) VALUES ($1, $2, $3)
				ON CONFLICT (agent_session_id, name) DO UPDATE SET value = EXCLUDED.value
			`, id, v.Name, v.Value)
		case agents.ScopeUser, agents.ScopeApp:
			user := key.User
			if v.Scope == agents.ScopeApp {
				user = ""
			}
			_, err = tx.Exec(ctx, `
				INSERT INTO agent_shared_state (app_name, user_id, name, value) VALUES ($1, $2, $3, $4)
				ON CONFLICT (app_name, user_id, name) DO UPDATE SET value = EXCLUDED.value
			`, key.App, user, v.Name, v.Value)
		}
		if err != nil {
			return fmt.Errorf("save state %q: %w", v.Name, err)
		}
	}
	return nil
}

// uniqueViolation is the PostgreSQL error code for a unique key violation.
const uniqueViolation = "23505"

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolation
}
