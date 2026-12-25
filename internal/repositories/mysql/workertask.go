package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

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

// WorkerTaskRepository is a MySQL-backed WorkerTaskRepository (ADR-0097). Leases follow the clock of
// the database, so the clocks of the replicas do not matter.
type WorkerTaskRepository struct {
	db *sql.DB
}

var _ repositories.WorkerTaskRepository = (*WorkerTaskRepository)(nil)

// NewWorkerTaskRepository creates a new MySQL-backed WorkerTaskRepository.
func NewWorkerTaskRepository(db *sql.DB) *WorkerTaskRepository {
	return &WorkerTaskRepository{db: db}
}

// Enqueue stores a task.
func (r *WorkerTaskRepository) Enqueue(ctx context.Context, task *workertask.Task) (bool, error) {
	stored := false
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		stored = false
		var id int64
		var retry int
		var finished bool
		err := tx.QueryRowContext(ctx, `
			SELECT id, retry, finished_at IS NOT NULL FROM worker_tasks
			WHERE workflow_id = ? AND exec_id = ? FOR UPDATE
		`, task.WorkflowID, task.ExecID).Scan(&id, &retry, &finished)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case retry == task.Retry && finished:
			_, err = tx.ExecContext(ctx, `UPDATE workflow_signals SET delivered_at = NULL WHERE signal_key = ?`,
				signals.WorkerResultKey(id))
			return err
		case retry >= task.Retry:
			return nil
		default:
			if _, err := tx.ExecContext(ctx, `DELETE FROM worker_tasks WHERE id = ?`, id); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO worker_tasks
				(workflow_id, exec_id, package_id, function_id, environment, retry, accepts_files, input_ref)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, task.WorkflowID, task.ExecID, task.PackageID, task.FunctionID, task.Environment, task.Retry,
			task.AcceptsFiles, task.InputRef)
		if isDuplicateEntry(err) {
			return nil
		}
		if err != nil {
			return err
		}
		stored = true
		task.ID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return false, fmt.Errorf("mysql/workertask: enqueue %s: %w", task.ExecID, err)
	}
	return stored, nil
}

// Take gives free tasks to a worker.
func (r *WorkerTaskRepository) Take(ctx context.Context, req workertask.TakeRequest) ([]*workertask.Task, error) {
	where, args := `t.package_id = ? AND t.deliveries < ?`, []any{req.PackageID, req.MaxDeliveries}
	if len(req.FunctionIDs) > 0 {
		where += ` AND t.function_id IN (` + inPlaceholders(len(req.FunctionIDs)) + `)`
		for _, id := range req.FunctionIDs {
			args = append(args, id)
		}
	}
	var taken []*workertask.Task
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		free, err := lockFreeWorkerTasks(ctx, tx, where, args, req.Max)
		if err != nil || len(free) == 0 {
			taken = nil
			return err
		}
		lease := uuid.NewString()
		ids := make([]any, len(free))
		for i, t := range free {
			ids[i] = t.ID
		}
		in := `(` + inPlaceholders(len(ids)) + `)`
		//nolint:gosec // only "?" placeholders and fixed SQL are concatenated; values are bound as args
		_, err = tx.ExecContext(ctx, `
			UPDATE worker_tasks SET deliveries = deliveries + 1, lease = ?, worker = ?,
				free_at = NOW(6) + INTERVAL ? MICROSECOND
			WHERE id IN `+in,
			append([]any{lease, req.Worker, req.Lease.Microseconds()}, ids...)...)
		if err != nil {
			return err
		}
		//nolint:gosec // as above
		taken, err = queryWorkerTasks(ctx, tx, `SELECT `+workerTaskColumns+` FROM worker_tasks t WHERE t.id IN `+in+` ORDER BY t.id`, ids...)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("mysql/workertask: take: %w", err)
	}
	return taken, nil
}

// lockFreeWorkerTasks locks the tasks that no worker has, the oldest first, and skips the ones that
// another transaction is handing out.
func lockFreeWorkerTasks(ctx context.Context, tx *sql.Tx, where string, args []any, limit int) ([]*workertask.Task, error) {
	return queryWorkerTasks(ctx, tx, `
		SELECT `+workerTaskColumns+` FROM worker_tasks t
		WHERE t.finished_at IS NULL AND t.free_at <= NOW(6) AND `+where+` AND `+workerTaskOpen+`
		ORDER BY t.id LIMIT ? FOR UPDATE SKIP LOCKED
	`, append(args[:len(args):len(args)], limit)...)
}

func queryWorkerTasks(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]*workertask.Task, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var tasks []*workertask.Task
	for rows.Next() {
		t, err := scanWorkerTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

func scanWorkerTask(row rowScanner) (*workertask.Task, error) {
	var t workertask.Task
	err := row.Scan(&t.ID, &t.WorkflowID, &t.ExecID, &t.PackageID, &t.FunctionID, &t.Environment, &t.Retry,
		&t.AcceptsFiles, &t.InputRef, &t.Deliveries, &t.Lease, &t.Worker, &t.FreeAt)
	return &t, err
}

// Find returns a task.
func (r *WorkerTaskRepository) Find(ctx context.Context, id int64) (*workertask.Task, error) {
	t, err := scanWorkerTask(r.db.QueryRowContext(ctx, `SELECT `+workerTaskColumns+` FROM worker_tasks t WHERE t.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, workertask.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mysql/workertask: find %d: %w", id, err)
	}
	return t, nil
}

// updateHeld changes the unfinished task that the lease has.
func (r *WorkerTaskRepository) updateHeld(ctx context.Context, set string, id int64, lease string, args ...any) error {
	//nolint:gosec // G202: set is a constant of this file
	res, err := r.db.ExecContext(ctx, `UPDATE worker_tasks t SET `+set+`
		WHERE t.id = ? AND t.lease = ? AND t.lease <> '' AND t.finished_at IS NULL AND `+workerTaskOpen,
		append(args, id, lease)...)
	if err != nil {
		return fmt.Errorf("mysql/workertask: update %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("mysql/workertask: update %d: %w", id, err)
	}
	if n == 0 {
		return workertask.ErrLeaseLost
	}
	return nil
}

// Renew makes the lease last longer.
func (r *WorkerTaskRepository) Renew(ctx context.Context, id int64, lease string, d time.Duration) (time.Time, error) {
	if err := r.updateHeld(ctx, `t.free_at = NOW(6) + INTERVAL ? MICROSECOND`, id, lease, d.Microseconds()); err != nil {
		return time.Time{}, err
	}
	t, err := r.Find(ctx, id)
	if errors.Is(err, workertask.ErrNotFound) {
		return time.Time{}, workertask.ErrLeaseLost
	}
	if err != nil {
		return time.Time{}, err
	}
	return t.FreeAt, nil
}

// Release gives a task back.
func (r *WorkerTaskRepository) Release(ctx context.Context, id int64, lease string) error {
	return r.updateHeld(ctx, `t.lease = '', t.worker = '', t.deliveries = t.deliveries - 1, t.free_at = NOW(6)`, id, lease)
}

// Finish ends a task and stores its result.
func (r *WorkerTaskRepository) Finish(ctx context.Context, id int64, lease string, result *signals.Signal) (bool, error) {
	stored := false
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		stored = false
		var holder string
		var finished, open bool
		err := tx.QueryRowContext(ctx, `
			SELECT t.lease, t.finished_at IS NOT NULL, `+workerTaskOpen+` FROM worker_tasks t WHERE t.id = ? FOR UPDATE
		`, id).Scan(&holder, &finished, &open)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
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
		return false, fmt.Errorf("mysql/workertask: finish %d: %w", id, err)
	}
	return stored, nil
}

func finishWorkerTask(ctx context.Context, tx *sql.Tx, id int64, lease string, result *signals.Signal) error {
	if _, err := tx.ExecContext(ctx, `UPDATE worker_tasks SET finished_at = NOW(6), lease = ? WHERE id = ?`, lease, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO workflow_signals (signal_key, workflow_id, kind, payload) VALUES (?, ?, ?, ?)
	`, result.Key, result.WorkflowID, string(result.Kind), []byte(result.Payload))
	if err != nil {
		return err
	}
	result.ID, err = res.LastInsertId()
	return err
}

// FailOverdue ends the tasks that no worker is going to finish.
func (r *WorkerTaskRepository) FailOverdue(
	ctx context.Context, q workertask.Overdue, fail func(*workertask.Task) (*signals.Signal, error),
) ([]*signals.Signal, error) {
	var failed []*signals.Signal
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		failed = nil
		overdue, err := lockFreeWorkerTasks(ctx, tx,
			`(t.deliveries >= ? OR t.free_at <= NOW(6) - INTERVAL ? MICROSECOND)`,
			[]any{q.MaxDeliveries, q.WaitedFor.Microseconds()}, q.Limit)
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
		return nil, fmt.Errorf("mysql/workertask: fail overdue: %w", err)
	}
	return failed, nil
}

// Drop removes the unfinished tasks of some steps.
func (r *WorkerTaskRepository) Drop(ctx context.Context, workflowID workflow.ID, execIDs ...workflow.ExecID) error {
	if len(execIDs) == 0 {
		return nil
	}
	args := []any{workflowID}
	for _, id := range execIDs {
		args = append(args, id)
	}
	//nolint:gosec // only "?" placeholders are concatenated
	if _, err := r.db.ExecContext(ctx, `DELETE FROM worker_tasks WHERE workflow_id = ? AND finished_at IS NULL AND exec_id IN (`+
		inPlaceholders(len(execIDs))+`)`, args...); err != nil {
		return fmt.Errorf("mysql/workertask: drop tasks of %s: %w", workflowID, err)
	}
	return nil
}

// Withdraw removes the tasks that no worker ever took.
func (r *WorkerTaskRepository) Withdraw(ctx context.Context, workflowID workflow.ID) ([]workflow.ExecID, error) {
	var withdrawn []workflow.ExecID
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		withdrawn = nil
		tasks, err := queryWorkerTasks(ctx, tx, `
			SELECT `+workerTaskColumns+` FROM worker_tasks t
			WHERE t.workflow_id = ? AND t.finished_at IS NULL AND t.deliveries = 0 FOR UPDATE
		`, workflowID)
		if err != nil {
			return err
		}
		for _, t := range tasks {
			if _, err := tx.ExecContext(ctx, `DELETE FROM worker_tasks WHERE id = ?`, t.ID); err != nil {
				return err
			}
			withdrawn = append(withdrawn, t.ExecID)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("mysql/workertask: withdraw tasks of %s: %w", workflowID, err)
	}
	return withdrawn, nil
}
