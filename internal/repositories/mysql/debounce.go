package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

// DebounceRepository implements DebounceRepository backed by MySQL. Every change of an open window
// starts by locking its row, so the replicas take turns.
type DebounceRepository struct {
	db *sql.DB
}

// NewDebounceRepository creates a new MySQL-backed DebounceRepository.
func NewDebounceRepository(db *sql.DB) repositories.DebounceRepository {
	return &DebounceRepository{db: db}
}

// Join adds the workflow to the open window of its key, or opens one.
func (r *DebounceRepository) Join(nodeID string, req repositories.DebounceRequest) (repositories.DebounceState, string, error) {
	ctx := context.Background()
	var (
		state    repositories.DebounceState
		replaced string
	)
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		replaced = ""
		known, err := debounceState(ctx, tx, req.WorkflowID, &state)
		if err != nil || known {
			return err
		}
		windowID, waiting, err := lockDebounceWindow(ctx, tx, req)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO debounce_events (window_id, workflow_id) VALUES (?, ?)`, windowID, req.WorkflowID); err != nil {
			return err
		}
		if waiting == req.WorkflowID {
			state = repositories.DebounceWaits
			return nil
		}
		var latest bool
		// Locking reads, because the other workflow may be newer than the snapshot of this transaction.
		if err := tx.QueryRowContext(ctx, `
			SELECT (SELECT id FROM workflows WHERE workflow_id = ? FOR SHARE)
			     > (SELECT id FROM workflows WHERE workflow_id = ? FOR SHARE)
		`, req.WorkflowID, waiting).Scan(&latest); err != nil {
			return err
		}
		if !latest {
			state = repositories.DebounceJoined
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE debounce_windows
			SET workflow_id = ?,
			    start_at = LEAST(NOW(6) + INTERVAL ? MICROSECOND, first_at + INTERVAL ? MICROSECOND)
			WHERE id = ?
		`, req.WorkflowID, req.Wait.Microseconds(), req.MaxWait.Microseconds(), windowID); err != nil {
			return err
		}
		state, replaced = repositories.DebounceWaits, waiting
		return claimForNode(ctx, tx, nodeID, waiting)
	})
	if err != nil {
		return 0, "", fmt.Errorf("mysql/debounce: join: %w", err)
	}
	return state, replaced, nil
}

// debounceState reads the state of a workflow that already joined a window.
func debounceState(ctx context.Context, tx *sql.Tx, workflowID string, state *repositories.DebounceState) (bool, error) {
	var runs, open bool
	err := tx.QueryRowContext(ctx, `
		SELECT w.workflow_id = e.workflow_id, w.is_open IS NOT NULL
		FROM debounce_events e JOIN debounce_windows w ON w.id = e.window_id
		WHERE e.workflow_id = ?
	`, workflowID).Scan(&runs, &open)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	switch {
	case !runs:
		*state = repositories.DebounceJoined
	case open:
		*state = repositories.DebounceWaits
	default:
		*state = repositories.DebounceReady
	}
	return err == nil, err
}

// lockDebounceWindow opens the window of the key if needed, locks its row until the transaction ends
// and returns the workflow that waits in it.
func lockDebounceWindow(ctx context.Context, tx *sql.Tx, req repositories.DebounceRequest) (int64, string, error) {
	res, err := tx.ExecContext(ctx, `
		INSERT INTO debounce_windows (schema_id, key_value, workflow_id, is_open, first_at, start_at)
		VALUES (?, ?, ?, TRUE, NOW(6), NOW(6) + INTERVAL ? MICROSECOND)
		ON DUPLICATE KEY UPDATE id = LAST_INSERT_ID(id)
	`, req.SchemaID, req.Key, req.WorkflowID, min(req.Wait, req.MaxWait).Microseconds())
	if err != nil {
		return 0, "", err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, "", err
	}
	var waiting string
	// A locking read sees the row as it is now, and not as it was when the transaction began.
	err = tx.QueryRowContext(ctx, `SELECT workflow_id FROM debounce_windows WHERE id = ? FOR UPDATE`, id).Scan(&waiting)
	return id, waiting, err
}

func claimForNode(ctx context.Context, tx *sql.Tx, nodeID, workflowID string) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE workflows SET claimed_by = ?, claimed_at = NOW(6), updated_at = NOW(6)
		WHERE workflow_id = ?
	`, nodeID, workflowID)
	return err
}

// Leave closes the window in which the workflow waits and claims the workflow for nodeID.
func (r *DebounceRepository) Leave(nodeID, workflowID string) (bool, error) {
	ctx := context.Background()
	var left bool
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		left = false
		res, err := tx.ExecContext(ctx,
			`UPDATE debounce_windows SET is_open = NULL WHERE workflow_id = ? AND is_open`, workflowID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		left = true
		return claimForNode(ctx, tx, nodeID, workflowID)
	})
	if err != nil {
		return false, fmt.Errorf("mysql/debounce: leave: %w", err)
	}
	return left, nil
}

// Close closes the windows whose time has come and claims their workflows for nodeID.
func (r *DebounceRepository) Close(nodeID string) ([]repositories.DebouncedWorkflow, error) {
	ctx := context.Background()
	due, err := queryColumn[int64](ctx, r.db, `
		SELECT id FROM debounce_windows
		WHERE is_open = TRUE AND start_at <= NOW(6)
		ORDER BY start_at LIMIT ?
	`, repositories.MaxClosedWindows)
	if err != nil {
		return nil, fmt.Errorf("mysql/debounce: find due windows: %w", err)
	}
	var closed []repositories.DebouncedWorkflow
	for _, id := range due {
		wf, err := r.closeWindow(ctx, nodeID, id)
		if err != nil {
			// The caller must start what was closed before the error.
			return closed, fmt.Errorf("mysql/debounce: close: %w", err)
		}
		if wf != nil {
			closed = append(closed, *wf)
		}
	}
	return closed, nil
}

func (r *DebounceRepository) closeWindow(ctx context.Context, nodeID string, id int64) (*repositories.DebouncedWorkflow, error) {
	var closed *repositories.DebouncedWorkflow
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		closed = nil
		var wf repositories.DebouncedWorkflow
		err := tx.QueryRowContext(ctx, `
			SELECT workflow_id, schema_id FROM debounce_windows
			WHERE id = ? AND is_open AND start_at <= NOW(6)
			FOR UPDATE SKIP LOCKED
		`, id).Scan(&wf.WorkflowID, &wf.SchemaID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // another replica took it, or another event moved it
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE debounce_windows SET is_open = NULL WHERE id = ?`, id); err != nil {
			return err
		}
		closed = &wf
		return claimForNode(ctx, tx, nodeID, wf.WorkflowID)
	})
	if err != nil {
		return nil, err
	}
	return closed, nil
}

// AnyOpen reports whether some window is open.
func (r *DebounceRepository) AnyOpen() (bool, error) {
	var open bool
	err := r.db.QueryRowContext(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM debounce_windows WHERE is_open = TRUE)`).Scan(&open)
	if err != nil {
		return false, fmt.Errorf("mysql/debounce: any open: %w", err)
	}
	return open, nil
}

// JoinedInto returns the workflow that runs in the place of this one.
func (r *DebounceRepository) JoinedInto(workflowID string) (string, error) {
	var id string
	err := r.db.QueryRowContext(context.Background(), `
		SELECT w.workflow_id FROM debounce_events e JOIN debounce_windows w ON w.id = e.window_id
		WHERE e.workflow_id = ? AND w.workflow_id <> e.workflow_id
	`, workflowID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("mysql/debounce: joined into: %w", err)
	}
	return id, nil
}
