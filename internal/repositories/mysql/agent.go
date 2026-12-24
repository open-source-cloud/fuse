package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	driver "github.com/go-sql-driver/mysql"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// AgentRepository is a MySQL-backed AgentRepository (ADR-0070).
type AgentRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.AgentRepository = (*AgentRepository)(nil)

// NewAgentRepository creates a new MySQL-backed AgentRepository.
func NewAgentRepository(db *sql.DB) *AgentRepository {
	return &AgentRepository{db: db}
}

const (
	agentSessionColumns = `id, app_name, user_id, session_id, COALESCE(workflow_id, ''), last_sequence, updated_at`
	agentSessionByKey   = `app_name = ? AND user_id = ? AND session_id = ?`
)

// CreateSession stores a session with its state.
func (r *AgentRepository) CreateSession(ctx context.Context, s agents.Session) error {
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO agent_sessions (app_name, user_id, session_id, workflow_id, updated_at)
			VALUES (?, ?, ?, NULLIF(?, ''), ?)
		`, s.Key.App, s.Key.User, s.Key.ID, s.WorkflowID.String(), s.UpdatedAt.UTC())
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		return saveAgentState(ctx, tx, id, s.Key, s.State)
	})
	if isDuplicateEntry(err) {
		return agents.ErrSessionExists
	}
	if err != nil {
		return fmt.Errorf("mysql/agent: create session: %w", err)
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
	return r.findSessions(ctx, `app_name = ? AND (? = '' OR user_id = ?)`, app, user, user)
}

// DeleteSession removes a session. Its events and state cascade.
func (r *AgentRepository) DeleteSession(ctx context.Context, key agents.SessionKey) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM agent_sessions WHERE `+agentSessionByKey, key.App, key.User, key.ID); err != nil {
		return fmt.Errorf("mysql/agent: delete session: %w", err)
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
		WHERE s.app_name = ? AND s.user_id = ? AND s.session_id = ?`
	args := []any{key.App, key.User, key.ID}
	if !filter.After.IsZero() {
		query += ` AND e.occurred_at >= ?`
		args = append(args, filter.After.UTC())
	}
	if filter.AfterSequence > 0 {
		args = append(args, filter.AfterSequence)
		query += ` AND e.sequence > ?`
	}
	query += ` ORDER BY e.sequence DESC`
	if filter.Last > 0 {
		query += ` LIMIT ?`
		args = append(args, filter.Last)
	}
	query += `) latest ORDER BY sequence`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/agent: events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	found := make([]agents.Event, 0)
	for rows.Next() {
		var e agents.Event
		if err := rows.Scan(&e.Sequence, &e.ID, &e.InvocationID, &e.Author, &e.OccurredAt, &e.Payload); err != nil {
			return nil, fmt.Errorf("mysql/agent: scan event: %w", err)
		}
		found = append(found, e)
	}
	return found, rows.Err()
}

// AppendEvent stores the next event of a session and changes state values.
func (r *AgentRepository) AppendEvent(ctx context.Context, key agents.SessionKey, e agents.Event, state []agents.StateValue) error {
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		var id, last int64
		// The row lock makes a second executor wait here and then see the new number.
		err := tx.QueryRowContext(ctx, `SELECT id, last_sequence FROM agent_sessions WHERE `+agentSessionByKey+` FOR UPDATE`,
			key.App, key.User, key.ID).Scan(&id, &last)
		if errors.Is(err, sql.ErrNoRows) {
			return agents.ErrSessionNotFound
		}
		if err != nil {
			return err
		}
		if last != e.Sequence-1 {
			return agents.ErrConflict
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_session_events (agent_session_id, sequence, event_id, invocation_id, author, occurred_at, payload)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`, id, e.Sequence, e.ID, e.InvocationID, e.Author, e.OccurredAt.UTC(), e.Payload); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET last_sequence = ?, updated_at = ? WHERE id = ?`,
			e.Sequence, e.OccurredAt.UTC(), id); err != nil {
			return err
		}
		return saveAgentState(ctx, tx, id, key, state)
	})
	if err != nil {
		return fmt.Errorf("mysql/agent: append event: %w", err)
	}
	return nil
}

// StartRun stores a run, or returns the stored one.
func (r *AgentRepository) StartRun(ctx context.Context, key agents.RunKey, at time.Time) (*agents.Run, error) {
	_, err := r.db.ExecContext(ctx, `INSERT INTO agent_runs (workflow_id, exec_id, started_at) VALUES (?, ?, ?)`,
		key.WorkflowID.String(), key.ExecID.String(), at.UTC())
	if err != nil && !isDuplicateEntry(err) {
		return nil, fmt.Errorf("mysql/agent: start run: %w", err)
	}
	run := agents.Run{Key: key}
	var workedMS int64
	if err := r.db.QueryRowContext(ctx, `
		SELECT started_at, prompt_tokens, completion_tokens, total_tokens, worked_ms
		FROM agent_runs WHERE workflow_id = ? AND exec_id = ?
	`, key.WorkflowID.String(), key.ExecID.String()).Scan(
		&run.StartedAt, &run.Usage.PromptTokens, &run.Usage.CompletionTokens, &run.Usage.TotalTokens, &workedMS,
	); err != nil {
		return nil, fmt.Errorf("mysql/agent: load run: %w", err)
	}
	run.Worked = time.Duration(workedMS) * time.Millisecond
	return &run, nil
}

// AddUsage adds tokens and working time to a run.
func (r *AgentRepository) AddUsage(ctx context.Context, key agents.RunKey, usage llm.Usage, worked time.Duration) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		id, err := agentRunID(ctx, tx, key)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE agent_runs SET prompt_tokens = prompt_tokens + ?, completion_tokens = completion_tokens + ?,
				total_tokens = total_tokens + ?, worked_ms = worked_ms + ?
			WHERE id = ?
		`, usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, worked.Milliseconds(), id); err != nil {
			return fmt.Errorf("mysql/agent: add usage: %w", err)
		}
		return nil
	})
}

// StartCall stores a call as running.
func (r *AgentRepository) StartCall(ctx context.Context, call agents.ToolCall) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		_, err := insertToolCall(ctx, tx, call)
		return err
	})
}

func insertToolCall(ctx context.Context, tx *sql.Tx, call agents.ToolCall) (int64, error) {
	runID, err := agentRunID(ctx, tx, call.Run)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO agent_tool_calls (agent_run_id, turn, call_id, tool, fingerprint, started_at, error)
		VALUES (?, ?, ?, ?, ?, ?, '')
	`, runID, call.Turn, call.CallID, call.Tool, call.Fingerprint, call.StartedAt.UTC())
	if isDuplicateEntry(err) {
		return 0, agents.ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("mysql/agent: start call: %w", err)
	}
	return res.LastInsertId()
}

// StartWait stores a slow call as running together with its wait.
func (r *AgentRepository) StartWait(ctx context.Context, w agents.Wait) error {
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		callID, err := insertToolCall(ctx, tx, w.Call)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agent_tool_waits (agent_tool_call_id, exec_id, function_id, state, restartable, reference, wake_at, input, bound_input)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, callID, w.ExecID.String(), w.FunctionID, string(w.State), w.Restartable, w.Reference, w.WakeAt, w.Input, w.Bound); err != nil {
			return fmt.Errorf("mysql/agent: start wait: %w", err)
		}
		return nil
	})
}

// SetWaitState changes how far the engine got with a wait.
func (r *AgentRepository) SetWaitState(ctx context.Context, execID workflow.ExecID, state agents.WaitState) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE agent_tool_waits SET state = ? WHERE exec_id = ?`, string(state), execID.String()); err != nil {
		return fmt.Errorf("mysql/agent: set wait state: %w", err)
	}
	return nil
}

const agentWaitQuery = `
	SELECT r.exec_id, c.turn, c.call_id, c.tool, c.fingerprint, c.started_at,
		w.exec_id, w.function_id, w.state, w.restartable, w.reference, w.wake_at, w.input, w.bound_input
	FROM agent_tool_waits w
	JOIN agent_tool_calls c ON c.id = w.agent_tool_call_id
	JOIN agent_runs r ON r.id = c.agent_run_id
	WHERE c.status = 'running' AND r.workflow_id = ?`

// Waits returns the open waits of a run in the order the model asked for them.
func (r *AgentRepository) Waits(ctx context.Context, key agents.RunKey) ([]agents.Wait, error) {
	return r.findWaits(ctx, key.WorkflowID, agentWaitQuery+` AND r.exec_id = ? ORDER BY c.id`, key.ExecID.String())
}

// FindWait returns the open wait of a workflow with the given execution id.
func (r *AgentRepository) FindWait(ctx context.Context, id workflow.ID, execID workflow.ExecID) (*agents.Wait, error) {
	found, err := r.findWaits(ctx, id, agentWaitQuery+` AND w.exec_id = ?`, execID.String())
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, agents.ErrWaitNotFound
	}
	return &found[0], nil
}

func (r *AgentRepository) findWaits(ctx context.Context, id workflow.ID, query, execID string) ([]agents.Wait, error) {
	rows, err := r.db.QueryContext(ctx, query, id.String(), execID)
	if err != nil {
		return nil, fmt.Errorf("mysql/agent: waits: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var found []agents.Wait
	for rows.Next() {
		var w agents.Wait
		var runExec, execID, state string
		if err := rows.Scan(&runExec, &w.Call.Turn, &w.Call.CallID, &w.Call.Tool, &w.Call.Fingerprint, &w.Call.StartedAt,
			&execID, &w.FunctionID, &state, &w.Restartable, &w.Reference, &w.WakeAt, &w.Input, &w.Bound); err != nil {
			return nil, fmt.Errorf("mysql/agent: scan wait: %w", err)
		}
		w.Call.Run = agents.RunKey{WorkflowID: id, ExecID: workflow.ExecID(runExec)}
		w.Call.Status, w.State, w.ExecID = agents.CallRunning, agents.WaitState(state), workflow.ExecID(execID)
		found = append(found, w)
	}
	return found, rows.Err()
}

// FinishCall stores the outcome of a running call.
func (r *AgentRepository) FinishCall(ctx context.Context, call agents.ToolCall) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE agent_tool_calls c JOIN agent_runs r ON r.id = c.agent_run_id
		SET c.status = ?, c.finished_at = ?, c.result = ?, c.error = ?
		WHERE r.workflow_id = ? AND r.exec_id = ? AND c.turn = ? AND c.call_id = ? AND c.status = 'running'
	`, string(call.Status), call.FinishedAt, call.Result, call.Error,
		call.Run.WorkflowID.String(), call.Run.ExecID.String(), call.Turn, call.CallID)
	if err != nil {
		return fmt.Errorf("mysql/agent: finish call: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("mysql/agent: finish call: %w", err)
	}
	if n == 0 {
		return agents.ErrConflict
	}
	return nil
}

// Calls returns the tool calls of a run in the order they started.
func (r *AgentRepository) Calls(ctx context.Context, key agents.RunKey) ([]agents.ToolCall, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT c.turn, c.call_id, c.tool, c.fingerprint, c.status, c.started_at, c.finished_at, c.result, c.error
		FROM agent_tool_calls c JOIN agent_runs r ON r.id = c.agent_run_id
		WHERE r.workflow_id = ? AND r.exec_id = ?
		ORDER BY c.id
	`, key.WorkflowID.String(), key.ExecID.String())
	if err != nil {
		return nil, fmt.Errorf("mysql/agent: calls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	found := make([]agents.ToolCall, 0)
	for rows.Next() {
		call := agents.ToolCall{Run: key}
		var status string
		if err := rows.Scan(&call.Turn, &call.CallID, &call.Tool, &call.Fingerprint, &status,
			&call.StartedAt, &call.FinishedAt, &call.Result, &call.Error); err != nil {
			return nil, fmt.Errorf("mysql/agent: scan call: %w", err)
		}
		call.Status = agents.CallStatus(status)
		found = append(found, call)
	}
	return found, rows.Err()
}

func agentRunID(ctx context.Context, tx *sql.Tx, key agents.RunKey) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM agent_runs WHERE workflow_id = ? AND exec_id = ?`,
		key.WorkflowID.String(), key.ExecID.String()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, agents.ErrRunNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("mysql/agent: find run: %w", err)
	}
	return id, nil
}

// findSessions loads sessions with their state.
func (r *AgentRepository) findSessions(ctx context.Context, where string, args ...any) ([]*agents.Session, error) {
	//nolint:gosec // only fixed SQL is concatenated; values are bound as args
	rows, err := r.db.QueryContext(ctx, `SELECT `+agentSessionColumns+` FROM agent_sessions WHERE `+where+
		` ORDER BY updated_at, user_id, session_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/agent: find sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	found, ids := make([]*agents.Session, 0), make([]int64, 0)
	for rows.Next() {
		var (
			s          agents.Session
			id         int64
			workflowID string
		)
		if err := rows.Scan(&id, &s.Key.App, &s.Key.User, &s.Key.ID, &workflowID, &s.LastSequence, &s.UpdatedAt); err != nil {
			return nil, fmt.Errorf("mysql/agent: scan session: %w", err)
		}
		s.WorkflowID = workflow.ID(workflowID)
		found, ids = append(found, &s), append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/agent: find sessions: %w", err)
	}
	for i, s := range found {
		if s.State, err = r.loadState(ctx, ids[i], s.Key); err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (r *AgentRepository) loadState(ctx context.Context, id int64, key agents.SessionKey) ([]agents.StateValue, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT 'session', name, value FROM agent_session_state WHERE agent_session_id = ?
		UNION ALL
		SELECT IF(user_id = '', 'app', 'user'), name, value FROM agent_shared_state
		WHERE app_name = ? AND user_id IN ('', ?)
	`, id, key.App, key.User)
	if err != nil {
		return nil, fmt.Errorf("mysql/agent: load state: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var state []agents.StateValue
	for rows.Next() {
		var (
			v     agents.StateValue
			scope string
		)
		if err := rows.Scan(&scope, &v.Name, &v.Value); err != nil {
			return nil, fmt.Errorf("mysql/agent: scan state: %w", err)
		}
		v.Scope = agents.StateScope(scope)
		state = append(state, v)
	}
	return state, rows.Err()
}

func saveAgentState(ctx context.Context, tx *sql.Tx, id int64, key agents.SessionKey, state []agents.StateValue) error {
	for _, v := range state {
		var err error
		switch v.Scope {
		case agents.ScopeSession:
			_, err = tx.ExecContext(ctx, `
				INSERT INTO agent_session_state (agent_session_id, name, value) VALUES (?, ?, ?) AS new
				ON DUPLICATE KEY UPDATE value = new.value
			`, id, v.Name, v.Value)
		case agents.ScopeUser, agents.ScopeApp:
			user := key.User
			if v.Scope == agents.ScopeApp {
				user = ""
			}
			_, err = tx.ExecContext(ctx, `
				INSERT INTO agent_shared_state (app_name, user_id, name, value) VALUES (?, ?, ?, ?) AS new
				ON DUPLICATE KEY UPDATE value = new.value
			`, key.App, user, v.Name, v.Value)
		}
		if err != nil {
			return fmt.Errorf("save state %q: %w", v.Name, err)
		}
	}
	return nil
}

func isDuplicateEntry(err error) bool {
	var mysqlErr *driver.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == errDuplicateEntry
}
