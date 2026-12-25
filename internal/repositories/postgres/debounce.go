package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

// DebounceRepository implements DebounceRepository backed by PostgreSQL. Every change of an open window
// starts by locking its row, so the replicas take turns.
type DebounceRepository struct {
	pool *pgxpool.Pool
}

// NewDebounceRepository creates a new PostgreSQL-backed DebounceRepository.
func NewDebounceRepository(pool *pgxpool.Pool) repositories.DebounceRepository {
	return &DebounceRepository{pool: pool}
}

// Join adds the workflow to the open window of its key, or opens one.
func (r *DebounceRepository) Join(nodeID string, req repositories.DebounceRequest) (repositories.DebounceState, string, error) {
	ctx := context.Background()
	var (
		state    repositories.DebounceState
		replaced string
	)
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		known, err := debounceState(ctx, tx, req.WorkflowID, &state)
		if err != nil || known {
			return err
		}
		windowID, waiting, err := lockDebounceWindow(ctx, tx, req)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO debounce_events (window_id, workflow_id) VALUES ($1, $2)`, windowID, req.WorkflowID); err != nil {
			return err
		}
		if waiting == req.WorkflowID {
			state = repositories.DebounceWaits
			return nil
		}
		var latest bool
		if err := tx.QueryRow(ctx, `
			SELECT (SELECT id FROM workflows WHERE workflow_id = $1) > (SELECT id FROM workflows WHERE workflow_id = $2)
		`, req.WorkflowID, waiting).Scan(&latest); err != nil {
			return err
		}
		if !latest {
			state = repositories.DebounceJoined
			return nil
		}
		if _, err := tx.Exec(ctx, `
			UPDATE debounce_windows
			SET workflow_id = $1,
			    start_at = LEAST(clock_timestamp() + INTERVAL '1 microsecond' * $2, first_at + INTERVAL '1 microsecond' * $3)
			WHERE id = $4
		`, req.WorkflowID, req.Wait.Microseconds(), req.MaxWait.Microseconds(), windowID); err != nil {
			return err
		}
		state, replaced = repositories.DebounceWaits, waiting
		return claimForNode(ctx, tx, nodeID, waiting)
	})
	if err != nil {
		return 0, "", fmt.Errorf("postgres/debounce: join: %w", err)
	}
	return state, replaced, nil
}

// debounceState reads the state of a workflow that already joined a window.
func debounceState(ctx context.Context, tx pgx.Tx, workflowID string, state *repositories.DebounceState) (bool, error) {
	var runs, open bool
	err := tx.QueryRow(ctx, `
		SELECT w.workflow_id = e.workflow_id, COALESCE(w.is_open, FALSE)
		FROM debounce_events e JOIN debounce_windows w ON w.id = e.window_id
		WHERE e.workflow_id = $1
	`, workflowID).Scan(&runs, &open)
	if errors.Is(err, pgx.ErrNoRows) {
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
func lockDebounceWindow(ctx context.Context, tx pgx.Tx, req repositories.DebounceRequest) (int64, string, error) {
	var (
		id      int64
		waiting string
	)
	err := tx.QueryRow(ctx, `
		INSERT INTO debounce_windows (schema_id, key_value, workflow_id, is_open, first_at, start_at)
		VALUES ($1, $2, $3, TRUE, clock_timestamp(), clock_timestamp() + INTERVAL '1 microsecond' * $4)
		ON CONFLICT (schema_id, key_value, is_open) DO UPDATE SET key_value = EXCLUDED.key_value
		RETURNING id, workflow_id
	`, req.SchemaID, req.Key, req.WorkflowID, min(req.Wait, req.MaxWait).Microseconds()).Scan(&id, &waiting)
	return id, waiting, err
}

func claimForNode(ctx context.Context, tx pgx.Tx, nodeID, workflowID string) error {
	_, err := tx.Exec(ctx, `
		UPDATE workflows SET claimed_by = $1, claimed_at = NOW(), updated_at = NOW()
		WHERE workflow_id = $2
	`, nodeID, workflowID)
	return err
}

// Leave closes the window in which the workflow waits and claims the workflow for nodeID.
func (r *DebounceRepository) Leave(nodeID, workflowID string) (bool, error) {
	ctx := context.Background()
	var left bool
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE debounce_windows SET is_open = NULL WHERE workflow_id = $1 AND is_open`, workflowID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		left = true
		return claimForNode(ctx, tx, nodeID, workflowID)
	})
	if err != nil {
		return false, fmt.Errorf("postgres/debounce: leave: %w", err)
	}
	return left, nil
}

// Close closes the windows whose time has come and claims their workflows for nodeID.
func (r *DebounceRepository) Close(nodeID string) ([]repositories.DebouncedWorkflow, error) {
	ctx := context.Background()
	rows, err := r.pool.Query(ctx, `
		SELECT id FROM debounce_windows
		WHERE is_open AND start_at <= NOW()
		ORDER BY start_at LIMIT $1
	`, repositories.MaxClosedWindows)
	if err != nil {
		return nil, fmt.Errorf("postgres/debounce: find due windows: %w", err)
	}
	due, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("postgres/debounce: find due windows: %w", err)
	}
	var closed []repositories.DebouncedWorkflow
	for _, id := range due {
		wf, err := r.closeWindow(ctx, nodeID, id)
		if err != nil {
			// The caller must start what was closed before the error.
			return closed, fmt.Errorf("postgres/debounce: close: %w", err)
		}
		if wf != nil {
			closed = append(closed, *wf)
		}
	}
	return closed, nil
}

func (r *DebounceRepository) closeWindow(ctx context.Context, nodeID string, id int64) (*repositories.DebouncedWorkflow, error) {
	var closed *repositories.DebouncedWorkflow
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var wf repositories.DebouncedWorkflow
		err := tx.QueryRow(ctx, `
			SELECT workflow_id, schema_id FROM debounce_windows
			WHERE id = $1 AND is_open AND start_at <= NOW()
			FOR UPDATE SKIP LOCKED
		`, id).Scan(&wf.WorkflowID, &wf.SchemaID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // another replica took it, or another event moved it
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE debounce_windows SET is_open = NULL WHERE id = $1`, id); err != nil {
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
	err := r.pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM debounce_windows WHERE is_open)`).Scan(&open)
	if err != nil {
		return false, fmt.Errorf("postgres/debounce: any open: %w", err)
	}
	return open, nil
}

// JoinedInto returns the workflow that runs in the place of this one.
func (r *DebounceRepository) JoinedInto(workflowID string) (string, error) {
	var id string
	err := r.pool.QueryRow(context.Background(), `
		SELECT w.workflow_id FROM debounce_events e JOIN debounce_windows w ON w.id = e.window_id
		WHERE e.workflow_id = $1 AND w.workflow_id <> e.workflow_id
	`, workflowID).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("postgres/debounce: joined into: %w", err)
	}
	return id, nil
}
