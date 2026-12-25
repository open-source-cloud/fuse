package repotest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// WorkerTaskStores holds the repositories that the worker task suite uses.
type WorkerTaskStores struct {
	Tasks repositories.WorkerTaskRepository
	// Signals is nil for a store that leaves the delivery to the caller.
	Signals repositories.SignalRepository
	// SaveWorkflow stores a new workflow.
	SaveWorkflow func(t *testing.T, id string)
	// EndWorkflow stores the end of a workflow.
	EndWorkflow func(t *testing.T, id string)
}

type workerTaskSuite struct{ WorkerTaskStores }

const (
	taskPackage  = "acme/erp"
	taskWorkflow = "wf-1"
	longLease    = time.Minute
	shortLease   = 20 * time.Millisecond
	maxTries     = 3
)

// WorkerTasks runs the tests every WorkerTaskRepository must pass. open returns empty stores.
func WorkerTasks(t *testing.T, open func(t *testing.T) WorkerTaskStores) {
	t.Helper()
	for name, test := range map[string]func(*workerTaskSuite, *testing.T){
		"a worker takes the oldest tasks of its package":       (*workerTaskSuite).takeInOrder,
		"a worker can ask for some functions":                  (*workerTaskSuite).takeFunctions,
		"no two workers get the same task":                     (*workerTaskSuite).concurrentTakes,
		"a task goes to another worker when its lease ends":    (*workerTaskSuite).leaseEnds,
		"a renewed lease keeps the task":                       (*workerTaskSuite).renew,
		"a released task is free and does not count":           (*workerTaskSuite).release,
		"a result counts once":                                 (*workerTaskSuite).finishOnce,
		"a late result counts while nobody else has the task":  (*workerTaskSuite).finishLate,
		"two results at the same time count once":              (*workerTaskSuite).concurrentFinishes,
		"the same try is stored once and a later one replaces": (*workerTaskSuite).enqueueAgain,
		"a result the engine did not use is delivered again":   (*workerTaskSuite).redeliver,
		"tasks of an ended workflow cannot be used":            (*workerTaskSuite).endedWorkflow,
		"a task nobody finishes fails":                         (*workerTaskSuite).overdue,
		"dropped tasks are gone":                               (*workerTaskSuite).drop,
		"only tasks that nobody took are withdrawn":            (*workerTaskSuite).withdraw,
	} {
		t.Run(name, func(t *testing.T) {
			s := &workerTaskSuite{open(t)}
			s.SaveWorkflow(t, taskWorkflow)
			test(s, t)
		})
	}
}

func newTask(exec string) *workertask.Task {
	return &workertask.Task{
		WorkflowID: taskWorkflow, ExecID: workflow.ExecID(exec), PackageID: taskPackage, FunctionID: "invoice",
		Environment: "staging", AcceptsFiles: true, InputRef: "input/" + exec,
	}
}

func (s *workerTaskSuite) enqueue(t *testing.T, execs ...string) {
	t.Helper()
	for _, exec := range execs {
		stored, err := s.Tasks.Enqueue(t.Context(), newTask(exec))
		require.NoError(t, err)
		require.True(t, stored)
	}
}

func (s *workerTaskSuite) take(t *testing.T, n int, lease time.Duration) []*workertask.Task {
	t.Helper()
	tasks, err := s.Tasks.Take(t.Context(), workertask.TakeRequest{
		PackageID: taskPackage, Max: n, Lease: lease, Worker: "w", MaxDeliveries: maxTries,
	})
	require.NoError(t, err)
	return tasks
}

func (s *workerTaskSuite) takeOne(t *testing.T, lease time.Duration) *workertask.Task {
	t.Helper()
	tasks := s.take(t, 1, lease)
	require.Len(t, tasks, 1)
	return tasks[0]
}

func resultOf(t *testing.T, task *workertask.Task) *signals.Signal {
	t.Helper()
	sig, err := signals.NewWorkerResult(task, workflow.NewFunctionSuccessOutput(map[string]any{"n": 1}))
	require.NoError(t, err)
	return sig
}

func execIDs(tasks []*workertask.Task) []string {
	ids := make([]string, len(tasks))
	for i, task := range tasks {
		ids[i] = task.ExecID.String()
	}
	return ids
}

func (s *workerTaskSuite) takeInOrder(t *testing.T) {
	s.enqueue(t, "a", "b", "c")
	other := newTask("other")
	other.PackageID = "acme/crm"
	_, err := s.Tasks.Enqueue(t.Context(), other)
	require.NoError(t, err)

	first := s.take(t, 2, longLease)
	second := s.take(t, 5, longLease)

	assert.Equal(t, []string{"a", "b"}, execIDs(first))
	assert.Equal(t, []string{"c"}, execIDs(second))
	want := newTask("a")
	want.ID, want.Deliveries, want.Worker, want.Lease, want.FreeAt = first[0].ID, 1, "w", first[0].Lease, first[0].FreeAt
	assert.Equal(t, want, first[0])
	assert.NotEmpty(t, first[0].Lease)
	assert.WithinDuration(t, time.Now().Add(longLease), first[0].FreeAt, 20*time.Second)

	found, err := s.Tasks.Find(t.Context(), first[0].ID)
	require.NoError(t, err)
	assert.Equal(t, taskPackage, found.PackageID)
	_, err = s.Tasks.Find(t.Context(), 999999)
	assert.ErrorIs(t, err, workertask.ErrNotFound)
}

func (s *workerTaskSuite) takeFunctions(t *testing.T) {
	s.enqueue(t, "a")
	b := newTask("b")
	b.FunctionID = "stock"
	_, err := s.Tasks.Enqueue(t.Context(), b)
	require.NoError(t, err)

	tasks, err := s.Tasks.Take(t.Context(), workertask.TakeRequest{
		PackageID: taskPackage, FunctionIDs: []string{"stock", "price"}, Max: 10, Lease: longLease, MaxDeliveries: maxTries,
	})

	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, execIDs(tasks))
}

func (s *workerTaskSuite) concurrentTakes(t *testing.T) {
	const total = 60
	for i := range total {
		s.enqueue(t, fmt.Sprintf("exec-%02d", i))
	}
	var mu sync.Mutex
	var got []string
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for empty := 0; empty < 5; {
				tasks, err := s.Tasks.Take(context.Background(), workertask.TakeRequest{
					PackageID: taskPackage, Max: 4, Lease: longLease, MaxDeliveries: maxTries,
				})
				if !assert.NoError(t, err) {
					return
				}
				if len(tasks) == 0 {
					empty++ // the rows may be locked by another worker for a moment
					time.Sleep(5 * time.Millisecond)
				}
				mu.Lock()
				got = append(got, execIDs(tasks)...)
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	assert.Len(t, got, total)
	slices.Sort(got)
	assert.Len(t, slices.Compact(got), total)
}

func (s *workerTaskSuite) leaseEnds(t *testing.T) {
	s.enqueue(t, "a")
	first := s.takeOne(t, shortLease)
	time.Sleep(3 * shortLease)

	second := s.takeOne(t, longLease)

	assert.Equal(t, first.ID, second.ID)
	assert.Equal(t, 2, second.Deliveries)
	_, err := s.Tasks.Renew(t.Context(), first.ID, first.Lease, longLease)
	require.ErrorIs(t, err, workertask.ErrLeaseLost)
	require.ErrorIs(t, s.Tasks.Release(t.Context(), first.ID, first.Lease), workertask.ErrLeaseLost)
	_, err = s.Tasks.Finish(t.Context(), first.ID, first.Lease, resultOf(t, first))
	require.ErrorIs(t, err, workertask.ErrLeaseLost, "the worker that lost the task cannot answer for the one that has it")
	stored, err := s.Tasks.Finish(t.Context(), second.ID, second.Lease, resultOf(t, second))
	require.NoError(t, err)
	assert.True(t, stored)
}

func (s *workerTaskSuite) renew(t *testing.T) {
	s.enqueue(t, "a")
	task := s.takeOne(t, 200*time.Millisecond)

	until, err := s.Tasks.Renew(t.Context(), task.ID, task.Lease, longLease)

	require.NoError(t, err)
	assert.True(t, until.After(task.FreeAt.Add(longLease/2)))
	time.Sleep(250 * time.Millisecond)
	assert.Empty(t, s.take(t, 1, longLease))
	_, err = s.Tasks.Renew(t.Context(), task.ID, "", longLease)
	assert.ErrorIs(t, err, workertask.ErrLeaseLost)
}

func (s *workerTaskSuite) release(t *testing.T) {
	s.enqueue(t, "a")
	task := s.takeOne(t, longLease)

	require.NoError(t, s.Tasks.Release(t.Context(), task.ID, task.Lease))

	_, err := s.Tasks.Finish(t.Context(), task.ID, "", resultOf(t, task))
	require.ErrorIs(t, err, workertask.ErrLeaseLost, "a free task has no lease to answer with")
	again := s.takeOne(t, longLease)
	assert.Equal(t, 1, again.Deliveries)
}

func (s *workerTaskSuite) finishOnce(t *testing.T) {
	s.enqueue(t, "a")
	task := s.takeOne(t, longLease)

	first, err := s.Tasks.Finish(t.Context(), task.ID, task.Lease, resultOf(t, task))
	require.NoError(t, err)
	second, err := s.Tasks.Finish(t.Context(), task.ID, task.Lease, resultOf(t, task))
	require.NoError(t, err)

	assert.True(t, first)
	assert.False(t, second)
	assert.Empty(t, s.take(t, 1, longLease))
	_, err = s.Tasks.Renew(t.Context(), task.ID, task.Lease, longLease)
	require.ErrorIs(t, err, workertask.ErrLeaseLost)
	assert.Equal(t, []string{signals.WorkerResultKey(task.ID)}, s.pending(t))
}

// pending claims the signals that wait for the workflow.
func (s *workerTaskSuite) pending(t *testing.T) []string {
	t.Helper()
	if s.Signals == nil {
		t.Skip("the store keeps no signals")
	}
	claimed, err := s.Signals.ClaimPending("", 10)
	require.NoError(t, err)
	keys := make([]string, len(claimed))
	for i, sig := range claimed {
		keys[i] = sig.Key
	}
	return keys
}

func (s *workerTaskSuite) finishLate(t *testing.T) {
	s.enqueue(t, "a")
	task := s.takeOne(t, shortLease)
	time.Sleep(3 * shortLease)

	stored, err := s.Tasks.Finish(t.Context(), task.ID, task.Lease, resultOf(t, task))

	require.NoError(t, err)
	assert.True(t, stored)
}

func (s *workerTaskSuite) concurrentFinishes(t *testing.T) {
	s.enqueue(t, "a")
	task := s.takeOne(t, longLease)
	stored := make(chan bool, 5)
	var wg sync.WaitGroup
	for range cap(stored) {
		sig := resultOf(t, task)
		wg.Go(func() {
			ok, err := s.Tasks.Finish(context.Background(), task.ID, task.Lease, sig)
			assert.NoError(t, err)
			stored <- ok
		})
	}
	wg.Wait()
	close(stored)

	count := 0
	for ok := range stored {
		if ok {
			count++
		}
	}
	assert.Equal(t, 1, count)
}

func (s *workerTaskSuite) enqueueAgain(t *testing.T) {
	s.enqueue(t, "a")
	first := s.takeOne(t, longLease)

	stored, err := s.Tasks.Enqueue(t.Context(), newTask("a"))
	require.NoError(t, err)
	assert.False(t, stored, "the engine restarted while a worker has the task")
	assert.Empty(t, s.take(t, 1, longLease))

	retry := newTask("a")
	retry.Retry = 1
	stored, err = s.Tasks.Enqueue(t.Context(), retry)
	require.NoError(t, err)
	assert.True(t, stored)
	_, err = s.Tasks.Finish(t.Context(), first.ID, first.Lease, resultOf(t, first))
	require.ErrorIs(t, err, workertask.ErrLeaseLost, "the result of an earlier try is late")

	stored, err = s.Tasks.Enqueue(t.Context(), newTask("a"))
	require.NoError(t, err)
	assert.False(t, stored, "an earlier try does not replace a later one")
	second := s.takeOne(t, longLease)
	assert.Equal(t, 1, second.Retry)
	assert.Equal(t, 1, second.Deliveries)
}

func (s *workerTaskSuite) redeliver(t *testing.T) {
	s.enqueue(t, "a")
	task := s.takeOne(t, longLease)
	_, err := s.Tasks.Finish(t.Context(), task.ID, task.Lease, resultOf(t, task))
	require.NoError(t, err)
	require.Len(t, s.pending(t), 1)
	require.Empty(t, s.pending(t))

	stored, err := s.Tasks.Enqueue(t.Context(), newTask("a"))

	require.NoError(t, err)
	assert.False(t, stored)
	assert.Equal(t, []string{signals.WorkerResultKey(task.ID)}, s.pending(t))
}

func (s *workerTaskSuite) endedWorkflow(t *testing.T) {
	s.enqueue(t, "a", "b")
	task := s.takeOne(t, longLease)
	s.EndWorkflow(t, taskWorkflow)

	assert.Empty(t, s.take(t, 1, longLease))
	_, err := s.Tasks.Renew(t.Context(), task.ID, task.Lease, longLease)
	require.ErrorIs(t, err, workertask.ErrLeaseLost)
	_, err = s.Tasks.Finish(t.Context(), task.ID, task.Lease, resultOf(t, task))
	require.ErrorIs(t, err, workertask.ErrLeaseLost)
	assert.Empty(t, s.failOverdue(t, 0))
}

func (s *workerTaskSuite) failOverdue(t *testing.T, waited time.Duration) []string {
	t.Helper()
	var failed []string
	sigs, err := s.Tasks.FailOverdue(t.Context(), workertask.Overdue{WaitedFor: waited, MaxDeliveries: maxTries, Limit: 10},
		func(task *workertask.Task) (*signals.Signal, error) {
			failed = append(failed, task.ExecID.String())
			return resultOf(t, task), nil
		})
	require.NoError(t, err)
	require.Len(t, sigs, len(failed))
	return failed
}

func (s *workerTaskSuite) overdue(t *testing.T) {
	s.enqueue(t, "crashes")
	var last *workertask.Task
	for range maxTries {
		// Long enough for the next call to come before it ends, also on a slow machine.
		lease := 15 * shortLease
		last = s.takeOne(t, lease)
		assert.Empty(t, s.failOverdue(t, time.Hour), "a worker still has it")
		time.Sleep(lease + shortLease)
	}
	assert.Empty(t, s.take(t, 1, longLease), "it was handed out too many times")
	s.enqueue(t, "waits")
	assert.Equal(t, []string{"crashes"}, s.failOverdue(t, time.Hour))
	assert.Empty(t, s.failOverdue(t, time.Hour), "it fails once")
	_, err := s.Tasks.Finish(t.Context(), last.ID, last.Lease, resultOf(t, last))
	require.ErrorIs(t, err, workertask.ErrLeaseLost)

	time.Sleep(3 * shortLease)
	assert.Equal(t, []string{"waits"}, s.failOverdue(t, shortLease))
}

func (s *workerTaskSuite) drop(t *testing.T) {
	s.enqueue(t, "a", "b", "c")
	task := s.takeOne(t, longLease)

	require.NoError(t, s.Tasks.Drop(t.Context(), taskWorkflow, "a", "b"))
	require.NoError(t, s.Tasks.Drop(t.Context(), taskWorkflow))
	require.NoError(t, s.Tasks.Drop(t.Context(), "another", "c"))

	_, err := s.Tasks.Renew(t.Context(), task.ID, task.Lease, longLease)
	require.ErrorIs(t, err, workertask.ErrLeaseLost)
	assert.Equal(t, []string{"c"}, execIDs(s.take(t, 5, longLease)))
}

func (s *workerTaskSuite) withdraw(t *testing.T) {
	s.enqueue(t, "finished", "taken", "waits", "returned")
	finished, taken := s.takeOne(t, longLease), s.takeOne(t, longLease)
	_, err := s.Tasks.Finish(t.Context(), finished.ID, finished.Lease, resultOf(t, finished))
	require.NoError(t, err)

	none, err := s.Tasks.Withdraw(t.Context(), "another")
	require.NoError(t, err)
	withdrawn, err := s.Tasks.Withdraw(t.Context(), taskWorkflow)
	require.NoError(t, err)

	assert.Empty(t, none)
	assert.ElementsMatch(t, []workflow.ExecID{"waits", "returned"}, withdrawn)
	assert.Empty(t, s.take(t, 5, longLease))
	_, err = s.Tasks.Renew(t.Context(), taken.ID, taken.Lease, longLease)
	require.NoError(t, err, "the worker goes on")
}
