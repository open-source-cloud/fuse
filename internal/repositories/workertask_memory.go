package repositories

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type memoryWorkerTask struct {
	workertask.Task
	finished bool
}

func (t *memoryWorkerTask) copy() *workertask.Task {
	c := t.Task
	return &c
}

// MemoryWorkerTaskRepository is the WorkerTaskRepository of an engine without a database. It stores no
// signals: the caller sends them to the workflow.
type MemoryWorkerTaskRepository struct {
	mu     sync.Mutex
	ended  func(id workflow.ID) bool
	lastID int64
	tasks  map[int64]*memoryWorkerTask
}

var _ WorkerTaskRepository = (*MemoryWorkerTaskRepository)(nil)

// NewMemoryWorkerTaskRepository creates an empty repository. ended reports whether a workflow ended.
func NewMemoryWorkerTaskRepository(ended func(id workflow.ID) bool) *MemoryWorkerTaskRepository {
	return &MemoryWorkerTaskRepository{ended: ended, tasks: make(map[int64]*memoryWorkerTask)}
}

// Enqueue stores a task.
func (r *MemoryWorkerTaskRepository) Enqueue(_ context.Context, task *workertask.Task) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, existing := range r.tasks {
		if existing.WorkflowID != task.WorkflowID || existing.ExecID != task.ExecID {
			continue
		}
		if existing.Retry >= task.Retry {
			return false, nil
		}
		delete(r.tasks, id)
	}
	r.lastID++
	task.ID, task.FreeAt = r.lastID, time.Now()
	r.tasks[task.ID] = &memoryWorkerTask{Task: *task}
	return true, nil
}

// free returns the tasks that match and that no worker has, the oldest first.
func (r *MemoryWorkerTaskRepository) free(now time.Time, limit int, match func(*memoryWorkerTask) bool) []*memoryWorkerTask {
	var found []*memoryWorkerTask
	for _, t := range r.tasks {
		if !t.finished && !t.FreeAt.After(now) && match(t) && !r.ended(t.WorkflowID) {
			found = append(found, t)
		}
	}
	slices.SortFunc(found, func(a, b *memoryWorkerTask) int { return cmp.Compare(a.ID, b.ID) })
	return found[:min(len(found), limit)]
}

// Take gives free tasks to a worker.
func (r *MemoryWorkerTaskRepository) Take(_ context.Context, req workertask.TakeRequest) ([]*workertask.Task, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	free := r.free(now, req.Max, func(t *memoryWorkerTask) bool {
		return t.PackageID == req.PackageID && t.Deliveries < req.MaxDeliveries &&
			(len(req.FunctionIDs) == 0 || slices.Contains(req.FunctionIDs, t.FunctionID))
	})
	taken := make([]*workertask.Task, len(free))
	for i, t := range free {
		t.Deliveries++
		t.Lease, t.Worker, t.FreeAt = uuid.NewString(), req.Worker, now.Add(req.Lease)
		taken[i] = t.copy()
	}
	return taken, nil
}

// Find returns a task.
func (r *MemoryWorkerTaskRepository) Find(_ context.Context, id int64) (*workertask.Task, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.tasks[id]
	if !ok {
		return nil, workertask.ErrNotFound
	}
	return t.copy(), nil
}

// held returns the unfinished task that the lease has.
func (r *MemoryWorkerTaskRepository) held(id int64, lease string) (*memoryWorkerTask, error) {
	t, ok := r.tasks[id]
	if !ok || t.finished || lease == "" || t.Lease != lease || r.ended(t.WorkflowID) {
		return nil, workertask.ErrLeaseLost
	}
	return t, nil
}

// Renew makes the lease last longer.
func (r *MemoryWorkerTaskRepository) Renew(_ context.Context, id int64, lease string, d time.Duration) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, err := r.held(id, lease)
	if err != nil {
		return time.Time{}, err
	}
	t.FreeAt = time.Now().Add(d)
	return t.FreeAt, nil
}

// Release gives a task back.
func (r *MemoryWorkerTaskRepository) Release(_ context.Context, id int64, lease string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, err := r.held(id, lease)
	if err != nil {
		return err
	}
	t.Lease, t.Worker, t.FreeAt = "", "", time.Now()
	t.Deliveries--
	return nil
}

// Finish ends a task.
func (r *MemoryWorkerTaskRepository) Finish(_ context.Context, id int64, lease string, _ *signals.Signal) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.tasks[id]; ok && t.finished && lease != "" && t.Lease == lease {
		return false, nil
	}
	t, err := r.held(id, lease)
	if err != nil {
		return false, err
	}
	t.finished = true
	return true, nil
}

// FailOverdue ends the tasks that no worker is going to finish.
func (r *MemoryWorkerTaskRepository) FailOverdue(
	_ context.Context, q workertask.Overdue, fail func(*workertask.Task) (*signals.Signal, error),
) ([]*signals.Signal, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	overdue := r.free(now, q.Limit, func(t *memoryWorkerTask) bool {
		return t.Deliveries >= q.MaxDeliveries || !t.FreeAt.After(now.Add(-q.WaitedFor))
	})
	failed := make([]*signals.Signal, 0, len(overdue))
	for _, t := range overdue {
		sig, err := fail(t.copy())
		if err != nil {
			return failed, err
		}
		t.finished, t.Lease = true, ""
		failed = append(failed, sig)
	}
	return failed, nil
}

// Drop removes the unfinished tasks of some steps.
func (r *MemoryWorkerTaskRepository) Drop(_ context.Context, workflowID workflow.ID, execIDs ...workflow.ExecID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, t := range r.tasks {
		if t.WorkflowID == workflowID && !t.finished && slices.Contains(execIDs, t.ExecID) {
			delete(r.tasks, id)
		}
	}
	return nil
}

// Withdraw removes the tasks that no worker ever took.
func (r *MemoryWorkerTaskRepository) Withdraw(_ context.Context, workflowID workflow.ID) ([]workflow.ExecID, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var withdrawn []workflow.ExecID
	for id, t := range r.tasks {
		if t.WorkflowID == workflowID && !t.finished && t.Deliveries == 0 {
			withdrawn = append(withdrawn, t.ExecID)
			delete(r.tasks, id)
		}
	}
	return withdrawn, nil
}
