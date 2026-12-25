package repositories

import (
	"context"
	"time"

	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// WorkerTaskRepository keeps the steps that workers take (ADR-0097). A task of a workflow that ended
// cannot be taken, kept or finished.
type WorkerTaskRepository interface {
	// Enqueue stores a task. The same try of the same step is stored once, and a later try replaces
	// the earlier one. It returns false when there was nothing to store. When the try already has a
	// result, that result is delivered to the workflow again: the engine stopped before it used it.
	Enqueue(ctx context.Context, task *workertask.Task) (bool, error)
	// Take gives free tasks to a worker, the oldest first. Two workers never get the same one.
	Take(ctx context.Context, req workertask.TakeRequest) ([]*workertask.Task, error)
	// Find returns a task, or workertask.ErrNotFound.
	Find(ctx context.Context, id int64) (*workertask.Task, error)
	// Renew makes the lease last for d from now and returns its end, or workertask.ErrLeaseLost.
	Renew(ctx context.Context, id int64, lease string, d time.Duration) (time.Time, error)
	// Release gives a task back as if it had not been taken, or returns workertask.ErrLeaseLost.
	Release(ctx context.Context, id int64, lease string) error
	// Finish ends a task and stores the signal with its result, both or none. It returns false when
	// this lease had already finished the task, and workertask.ErrLeaseLost when it does not have it.
	Finish(ctx context.Context, id int64, lease string, result *signals.Signal) (bool, error)
	// FailOverdue ends the tasks that no worker is going to finish with the signal that fail returns.
	FailOverdue(ctx context.Context, q workertask.Overdue, fail func(*workertask.Task) (*signals.Signal, error)) ([]*signals.Signal, error)
	// Drop removes the unfinished tasks of some steps of a workflow.
	Drop(ctx context.Context, workflowID workflow.ID, execIDs ...workflow.ExecID) error
	// Withdraw removes the tasks of a workflow that no worker ever took, and returns their steps.
	Withdraw(ctx context.Context, workflowID workflow.ID) ([]workflow.ExecID, error)
}
