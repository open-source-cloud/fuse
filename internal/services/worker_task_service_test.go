package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const erp = "acme/erp"

// workflowInbox keeps what workflows got.
type workflowInbox struct {
	results []messaging.AsyncFunctionResultMessage
	notices []string
}

func (b *workflowInbox) Send(to, message any) error {
	switch msg := message.(type) {
	case cluster.Publish:
		if to != gen.Atom(actornames.PeerNoticesName) {
			return errors.New("notice for the wrong actor")
		}
		b.notices = append(b.notices, msg.Kind)
	case messaging.Message:
		b.results = append(b.results, msg.Args.(messaging.AsyncFunctionResultMessage))
	}
	return nil
}

type workerTaskFixture struct {
	*WorkerTaskService
	objects objectstore.ObjectStore
	inbox   *workflowInbox
}

func newWorkerTasks(options config.WorkerTasksConfig, stored map[string]string) workerTaskFixture {
	objects := objectstore.NewMemoryObjectStore()
	store := secrets.NewMemorySecretStore()
	for name, value := range stored {
		_ = store.Set(context.Background(), secrets.Scope{Environment: "production"}, name, value)
	}
	cfg := &config.Config{WorkerTasks: options, Environment: "production"}
	cfg.Files.MaxSizeMB, cfg.Sync.MaxWait = 1, time.Second
	tasks := repositories.NewMemoryWorkerTaskRepository(func(workflow.ID) bool { return false })
	return workerTaskFixture{
		WorkerTaskService: NewWorkerTaskService(cfg, tasks, nil, objects, store, runwait.NewHub()),
		objects:           objects, inbox: &workflowInbox{},
	}
}

func (f workerTaskFixture) enqueue(t *testing.T, input map[string]any) {
	t.Helper()
	err := f.Enqueue(t.Context(), f.inbox, &workertask.Task{
		WorkflowID: "wf-1", ExecID: "exec-1", StepKey: "step-key", PackageID: erp, FunctionID: "find", AcceptsFiles: true,
	}, input)
	require.NoError(t, err)
}

func (f workerTaskFixture) take(t *testing.T) []TakenTask {
	t.Helper()
	taken, _, err := f.Take(t.Context(), f.inbox, workertask.TakeRequest{PackageID: erp}, 0)
	require.NoError(t, err)
	return taken
}

var workerOptions = config.WorkerTasksConfig{Lease: time.Minute, MaxDeliveries: 3, TakeTimeout: time.Hour}

func TestWorkerTaskService_TakeAndFinish(t *testing.T) {
	f := newWorkerTasks(workerOptions, map[string]string{"ERP": "s3cret"})
	f.enqueue(t, map[string]any{"order": "7", "token": secrets.NewSecretValue("s3cret").WithRef(secrets.Ref{Name: "ERP"})})
	stored, err := f.objects.Get(t.Context(), "workflows/wf-1/worker-tasks/exec-1-0.json")
	require.NoError(t, err)
	assert.NotContains(t, string(stored), "s3cret")
	assert.Equal(t, []string{cluster.NoticeWorkerTask + erp}, f.inbox.notices)

	taken := f.take(t)
	require.Len(t, taken, 1)
	assert.Equal(t, map[string]any{"order": "7", "token": "s3cret"}, taken[0].Input)
	assert.Equal(t, "step-key", taken[0].StepKey, "the worker that takes it may ask another replica")
	assert.Empty(t, f.take(t), "a leased step is not given twice")

	result := TaskResult{Output: workflow.FunctionOutput{Data: map[string]any{"total": 9}}}
	require.NoError(t, f.Finish(t.Context(), f.inbox, taken[0].Task, taken[0].Lease, result))
	require.NoError(t, f.Finish(t.Context(), f.inbox, taken[0].Task, taken[0].Lease, result))

	require.Len(t, f.inbox.results, 1, "the same result twice counts once")
	assert.Equal(t, workflow.FunctionSuccess, f.inbox.results[0].Output.Status)
	assert.Equal(t, 0, *f.inbox.results[0].Retry)
}

func TestWorkerTaskService_TakeWaitsForAStep(t *testing.T) {
	f := newWorkerTasks(workerOptions, nil)
	got := make(chan int, 1)
	go func() {
		taken, _, _ := f.Take(t.Context(), f.inbox, workertask.TakeRequest{PackageID: erp}, time.Minute)
		got <- len(taken)
	}()
	time.Sleep(20 * time.Millisecond)

	f.enqueue(t, nil)

	assert.Equal(t, 1, <-got)
}

func TestWorkerTaskService_AMissingSecretFailsTheStep(t *testing.T) {
	f := newWorkerTasks(workerOptions, nil)
	f.enqueue(t, map[string]any{"token": secrets.NewSecretValue("s3cret").WithRef(secrets.Ref{Name: "DELETED"})})

	assert.Empty(t, f.take(t))

	require.Len(t, f.inbox.results, 1)
	assert.Equal(t, workflow.FunctionError, f.inbox.results[0].Output.Status)
	assert.Contains(t, f.inbox.results[0].Output.Data["error"], "DELETED")
}

func TestWorkerTaskService_AnInputThatCannotBeReadIsTriedAgain(t *testing.T) {
	f := newWorkerTasks(workerOptions, nil)
	f.enqueue(t, nil)
	require.NoError(t, f.objects.Delete(t.Context(), "workflows/wf-1/worker-tasks/exec-1-0.json"))

	assert.Empty(t, f.take(t))
	assert.Empty(t, f.inbox.results, "the store may answer when the lease ends")
}

func TestWorkerTaskService_Files(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		agent   bool
		lease   string
		wantErr error
	}{
		{name: "a key of the input", file: "out/report.csv"},
		{name: "another key", file: "out/other.csv", wantErr: ErrTaskFile},
		{name: "a call of an agent", file: "out/report.csv", agent: true, wantErr: ErrTaskFile},
		{name: "without the lease", file: "out/report.csv", lease: "guess", wantErr: workertask.ErrLeaseLost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWorkerTasks(workerOptions, nil)
			f.enqueue(t, map[string]any{"target": map[string]any{"file": "out/report.csv"}})
			task := f.take(t)[0]
			task.AcceptsFiles = !tt.agent
			lease := task.Lease
			if tt.lease != "" {
				lease = tt.lease
			}

			err := f.Finish(t.Context(), f.inbox, task.Task, lease, TaskResult{
				Files: []transport.OutputFile{{File: tt.file, Content: []byte("a,b")}},
			})

			saved, existsErr := f.files.Exists(t.Context(), tt.file)
			require.NoError(t, existsErr)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.False(t, saved)
				assert.Empty(t, f.inbox.results)
				return
			}
			require.NoError(t, err)
			assert.True(t, saved)
			assert.Len(t, f.inbox.results, 1)
		})
	}
}

func TestWorkerTaskService_Finish_RefusesOtherStatuses(t *testing.T) {
	f := newWorkerTasks(workerOptions, nil)
	f.enqueue(t, nil)
	task := f.take(t)[0]

	err := f.Finish(t.Context(), f.inbox, task.Task, task.Lease, TaskResult{Output: workflow.FunctionOutput{Status: workflow.FunctionWaiting}})

	assert.ErrorIs(t, err, ErrTaskOutput)
}

func TestWorkerTaskService_FailOverdue(t *testing.T) {
	tests := []struct {
		name    string
		options config.WorkerTasksConfig
		take    bool
		want    string
	}{
		{name: "nobody took it", options: config.WorkerTasksConfig{Lease: time.Minute, MaxDeliveries: 3, TakeTimeout: time.Millisecond}, want: "no worker took acme/erp/find in 1ms"},
		{name: "every worker stopped", options: config.WorkerTasksConfig{Lease: time.Minute, MaxDeliveries: 1, TakeTimeout: time.Hour}, take: true, want: "1 worker(s) took acme/erp/find and stopped before the result"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newWorkerTasks(tt.options, nil)
			f.enqueue(t, nil)
			if tt.take {
				task := f.take(t)[0]
				_, err := f.tasks.Renew(t.Context(), task.ID, task.Lease, time.Millisecond)
				require.NoError(t, err)
			}
			time.Sleep(5 * time.Millisecond)

			failed, err := f.FailOverdue(t.Context(), f.inbox)

			require.NoError(t, err)
			require.Equal(t, 1, failed)
			require.Len(t, f.inbox.results, 1)
			assert.Equal(t, tt.want, f.inbox.results[0].Output.Data["error"])
		})
	}
}

func TestWorkerTaskService_LeaseIsLimited(t *testing.T) {
	f := newWorkerTasks(workerOptions, nil)
	for asked, want := range map[time.Duration]time.Duration{
		0: time.Minute, time.Millisecond: time.Second, 10 * time.Minute: 10 * time.Minute, 48 * time.Hour: time.Hour,
	} {
		assert.Equal(t, want, f.lease(asked), asked)
	}
}
