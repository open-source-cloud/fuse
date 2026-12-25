package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	workerTaskColumns = `t.id, t.workflow_id, t.exec_id, t.package_id, t.function_id, t.environment, t.retry,
		t.accepts_files, t.input_ref, t.deliveries, t.lease, t.worker, t.free_at`
	// workerTaskOpen leaves out the tasks of workflows that ended.
	workerTaskOpen = `EXISTS (SELECT 1 FROM workflows w
		WHERE w.workflow_id = t.workflow_id AND w.state NOT IN ('finished', 'error', 'cancelled'))`
)

// WorkerTaskRepository is a PostgreSQL-backed WorkerTaskRepository (ADR-0097). Leases follow the clock
// of the database, so the clocks of the replicas do not matter.
type WorkerTaskRepository struct {
	pool *pgxpool.Pool
}

var _ repositories.WorkerTaskRepository = (*WorkerTaskRepository)(nil)

// NewWorkerTaskRepository creates a new PostgreSQL-backed WorkerTaskRepository.
func NewWorkerTaskRepository(pool *pgxpool.Pool) *WorkerTaskRepository {
	return &WorkerTaskRepository{pool: pool}
}

// Enqueue stores a task.
func (r *WorkerTaskRepository) Enqueue(ctx context.Context, task *workertask.Task) (bool, error) {
	stored := false
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var id int64
		var retry int
		var finished bool
		err := tx.QueryRow(ctx, `
			SELECT id, retry, finished_at IS NOT NULL FROM worker_tasks
			WHERE workflow_id = $1 AND exec_id = $2 FOR UPDATE
		`, task.WorkflowID, task.ExecID).Scan(&id, &retry, &finished)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return err
		case retry == task.Retry && finished:
			_, err = tx.Exec(ctx, `UPDATE workflow_signals SET delivered_at = NULL WHERE signal_key = $1`,
				signals.WorkerResultKey(id))
			return err
		case retry >= task.Retry:
			return nil
		default:
			if _, err := tx.Exec(ctx, `DELETE FROM worker_tasks WHERE id = $1`, id); err != nil {
				return err
			}
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO worker_tasks
				(workflow_id, exec_id, package_id, function_id, environment, retry, accepts_files, input_ref)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (workflow_id, exec_id) DO NOTHING
			RETURNING id
		`, task.WorkflowID, task.ExecID, task.PackageID, task.FunctionID, task.Environment, task.Retry,
			task.AcceptsFiles, task.InputRef).Scan(&task.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		stored = err == nil
		return err
	})
	if err != nil {
		return false, fmt.Errorf("postgres/workertask: enqueue %s: %w", task.ExecID, err)
	}
	return stored, nil
}

// Take gives free tasks to a worker.
func (r *WorkerTaskRepository) Take(ctx context.Context, req workertask.TakeRequest) ([]*workertask.Task, error) {
	functions := req.FunctionIDs
	if functions == nil {
		functions = []string{}
	}
	rows, err := r.pool.Query(ctx, `
		WITH free AS (
			SELECT t.id FROM worker_tasks t
			WHERE t.finished_at IS NULL AND t.free_at <= NOW() AND t.package_id = $1 AND t.deliveries < $2
			  AND (cardinality($3::text[]) = 0 OR t.function_id = ANY ($3::text[])) AND `+workerTaskOpen+`
			ORDER BY t.id LIMIT $4 FOR UPDATE OF t SKIP LOCKED
		), taken AS (
			UPDATE worker_tasks t SET deliveries = t.deliveries + 1, lease = $5, worker = $6, free_at = NOW() + $7::interval
			FROM free WHERE t.id = free.id
			RETURNING `+workerTaskColumns+`
		)
		SELECT * FROM taken ORDER BY id
	`, req.PackageID, req.MaxDeliveries, functions, req.Max, uuid.NewString(), req.Worker, req.Lease)
	if err != nil {
		return nil, fmt.Errorf("postgres/workertask: take: %w", err)
	}
	taken, err := pgx.CollectRows(rows, scanWorkerTask)
	if err != nil {
		return nil, fmt.Errorf("postgres/workertask: take: %w", err)
	}
	return taken, nil
}

func scanWorkerTask(row pgx.CollectableRow) (*workertask.Task, error) {
	var t workertask.Task
	err := row.Scan(&t.ID, &t.WorkflowID, &t.ExecID, &t.PackageID, &t.FunctionID, &t.Environment, &t.Retry,
		&t.AcceptsFiles, &t.InputRef, &t.Deliveries, &t.Lease, &t.Worker, &t.FreeAt)
	return &t, err
}

// Find returns a task.
func (r *WorkerTaskRepository) Find(ctx context.Context, id int64) (*workertask.Task, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+workerTaskColumns+` FROM worker_tasks t WHERE t.id = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("postgres/workertask: find %d: %w", id, err)
	}
	t, err := pgx.CollectExactlyOneRow(rows, scanWorkerTask)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, workertask.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("postgres/workertask: find %d: %w", id, err)
	}
	return t, nil
}

// updateHeld changes the unfinished task that the lease has and returns its new free_at. The values
// of set start at $3.
func (r *WorkerTaskRepository) updateHeld(ctx context.Context, set string, id int64, lease string, args ...any) (time.Time, error) {
	var freeAt time.Time
	err := r.pool.QueryRow(ctx, `UPDATE worker_tasks t SET `+set+`
		WHERE t.id = $1 AND t.lease = $2 AND t.lease <> '' AND t.finished_at IS NULL AND `+workerTaskOpen+`
		RETURNING t.free_at`, append([]any{id, lease}, args...)...).Scan(&freeAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return freeAt, workertask.ErrLeaseLost
	}
	if err != nil {
		return freeAt, fmt.Errorf("postgres/workertask: update %d: %w", id, err)
	}
	return freeAt, nil
}

// Renew makes the lease last longer.
func (r *WorkerTaskRepository) Renew(ctx context.Context, id int64, lease string, d time.Duration) (time.Time, error) {
	return r.updateHeld(ctx, `free_at = NOW() + $3::interval`, id, lease, d)
}

// Release gives a task back.
func (r *WorkerTaskRepository) Release(ctx context.Context, id int64, lease string) error {
	_, err := r.updateHeld(ctx, `lease = '', worker = '', deliveries = t.deliveries - 1, free_at = NOW()`, id, lease)
	return err
}

// Finish ends a task and stores its result.
func (r *WorkerTaskRepository) Finish(ctx context.Context, id int64, lease string, result *signals.Signal) (bool, error) {
	stored := false
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var holder string
		var finished, open bool
		err := tx.QueryRow(ctx, `
			SELECT t.lease, t.finished_at IS NOT NULL, `+workerTaskOpen+` FROM worker_tasks t WHERE t.id = $1 FOR UPDATE OF t
		`, id).Scan(&holder, &finished, &open)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err != nil || lease == "" || holder != lease || (!finished && !open) {
			return workertask.ErrLeaseLost
		}
		if finished {
			return nil
		}
		stored = true
		return finishWorkerTask(ctx, tx, id, lease, result)
	})
	if err != nil {
		return false, fmt.Errorf("postgres/workertask: finish %d: %w", id, err)
	}
	return stored, nil
}

func finishWorkerTask(ctx context.Context, tx pgx.Tx, id int64, lease string, result *signals.Signal) error {
	if _, err := tx.Exec(ctx, `UPDATE worker_tasks SET finished_at = NOW(), lease = $2 WHERE id = $1`, id, lease); err != nil {
		return err
	}
	return tx.QueryRow(ctx, `
		INSERT INTO workflow_signals (signal_key, workflow_id, kind, payload) VALUES ($1, $2, $3, $4) RETURNING id
	`, result.Key, result.WorkflowID, string(result.Kind), []byte(result.Payload)).Scan(&result.ID)
}

// FailOverdue ends the tasks that no worker is going to finish.
func (r *WorkerTaskRepository) FailOverdue(
	ctx context.Context, q workertask.Overdue, fail func(*workertask.Task) (*signals.Signal, error),
) ([]*signals.Signal, error) {
	var failed []*signals.Signal
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT `+workerTaskColumns+` FROM worker_tasks t
			WHERE t.finished_at IS NULL AND t.free_at <= NOW()
			  AND (t.deliveries >= $1 OR t.free_at <= NOW() - $2::interval) AND `+workerTaskOpen+`
			ORDER BY t.id LIMIT $3 FOR UPDATE OF t SKIP LOCKED
		`, q.MaxDeliveries, q.WaitedFor, q.Limit)
		if err != nil {
			return err
		}
		overdue, err := pgx.CollectRows(rows, scanWorkerTask)
		if err != nil {
			return err
		}
		for _, t := range overdue {
			sig, err := fail(t)
			if err != nil {
				return err
			}
			if err := finishWorkerTask(ctx, tx, t.ID, "", sig); err != nil {
				return err
			}
			failed = append(failed, sig)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("postgres/workertask: fail overdue: %w", err)
	}
	return failed, nil
}

// Drop removes the unfinished tasks of some steps.
func (r *WorkerTaskRepository) Drop(ctx context.Context, workflowID workflow.ID, execIDs ...workflow.ExecID) error {
	ids := make([]string, len(execIDs))
	for i, id := range execIDs {
		ids[i] = id.String()
	}
	if _, err := r.pool.Exec(ctx,
		`DELETE FROM worker_tasks WHERE workflow_id = $1 AND finished_at IS NULL AND exec_id = ANY ($2)`, workflowID, ids); err != nil {
		return fmt.Errorf("postgres/workertask: drop tasks of %s: %w", workflowID, err)
	}
	return nil
}

// Withdraw removes the tasks that no worker ever took.
func (r *WorkerTaskRepository) Withdraw(ctx context.Context, workflowID workflow.ID) ([]workflow.ExecID, error) {
	rows, err := r.pool.Query(ctx, `
		DELETE FROM worker_tasks WHERE workflow_id = $1 AND finished_at IS NULL AND deliveries = 0 RETURNING exec_id
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("postgres/workertask: withdraw tasks of %s: %w", workflowID, err)
	}
	withdrawn, err := pgx.CollectRows(rows, pgx.RowTo[workflow.ExecID])
	if err != nil {
		return nil, fmt.Errorf("postgres/workertask: withdraw tasks of %s: %w", workflowID, err)
	}
	return withdrawn, nil
}
