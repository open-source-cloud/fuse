package services

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ergo.services/ergo/gen"
	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// maxTakenTasks bounds how many tasks one request takes.
	maxTakenTasks = 100
	// The lease a worker may ask for.
	minTaskLease = time.Second
	maxTaskLease = time.Hour
	// overdueBatch bounds how many tasks one look fails.
	overdueBatch = 100
)

var (
	// ErrTaskOutput is returned for a result with a status other than success or error.
	ErrTaskOutput = errors.New(`status must be "success" or "error"`)
	// ErrTaskFile is returned for a file that a worker may not save.
	ErrTaskFile = errors.New("the worker returned a file that cannot be saved")
)

type (
	// WorkerTaskService hands the steps of pull packages to workers and takes their results (ADR-0097).
	WorkerTaskService struct {
		tasks       repositories.WorkerTaskRepository
		signals     repositories.SignalRepository // nil with the memory driver
		objects     objectstore.ObjectStore
		secrets     secrets.SecretStore
		waiting     *runwait.Hub
		files       *files.Store
		options     config.WorkerTasksConfig
		environment string
		maxWait     time.Duration
	}

	// TakenTask is a task that a worker got, with the values of its secrets.
	TakenTask struct {
		*workertask.Task
		Input map[string]any
	}

	// TaskResult is what a worker answers.
	TaskResult struct {
		Output workflow.FunctionOutput
		Files  []transport.OutputFile
	}
)

var _ transport.WorkerTasks = (*WorkerTaskService)(nil)

// NewWorkerTaskService creates the service.
func NewWorkerTaskService(
	cfg *config.Config,
	tasks repositories.WorkerTaskRepository,
	signalStore repositories.SignalRepository,
	objects objectstore.ObjectStore,
	secretStore secrets.SecretStore,
	waiting *runwait.Hub,
) *WorkerTaskService {
	return &WorkerTaskService{
		tasks: tasks, signals: signalStore, objects: objects, secrets: secretStore, waiting: waiting,
		files:   files.New(objects).WithMaxSize(int64(cfg.Files.MaxSizeMB) << 20),
		options: cfg.WorkerTasks, environment: cfg.Environment, maxWait: cfg.Sync.MaxWait,
	}
}

// WorkerTaskKey is what a request for tasks of a package waits on.
func WorkerTaskKey(packageID string) string { return "worker-tasks:" + packageID }

// Enqueue stores a step and wakes the workers that wait for one, on every replica.
func (s *WorkerTaskService) Enqueue(ctx context.Context, sender workertask.Sender, task *workertask.Task, input map[string]any) error {
	stored, err := workertask.NewInput(input)
	if err != nil {
		return err
	}
	stored.StepKey = task.StepKey
	data, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("encode the input for the worker: %w", err)
	}
	task.InputRef = fmt.Sprintf("workflows/%s/worker-tasks/%s-%d.json", task.WorkflowID, task.ExecID, task.Retry)
	if err := s.objects.Put(ctx, task.InputRef, data); err != nil {
		return fmt.Errorf("store the input for the worker: %w", err)
	}
	isNew, err := s.tasks.Enqueue(ctx, task)
	if err != nil || !isNew {
		return err
	}
	s.free(sender, task.PackageID)
	return nil
}

func (s *WorkerTaskService) free(sender workertask.Sender, packageID string) {
	s.waiting.Changed(WorkerTaskKey(packageID))
	// Without a cluster there is no actor to take it.
	_ = sender.Send(gen.Atom(actornames.PeerNoticesName), cluster.Publish{Kind: cluster.NoticeWorkerTask + packageID})
}

// Take gives free tasks to a worker, or waits up to wait for one. It also returns the lease they have.
func (s *WorkerTaskService) Take(
	ctx context.Context, sender workertask.Sender, req workertask.TakeRequest, wait time.Duration,
) ([]TakenTask, time.Duration, error) {
	req.Max = min(max(req.Max, 1), maxTakenTasks)
	req.Lease = s.lease(req.Lease)
	req.MaxDeliveries = s.options.MaxDeliveries
	wait = max(min(wait, s.maxWait), 0)
	// A caller that hangs up must not leave the transaction half known.
	stay := context.WithoutCancel(ctx)

	taken, err := runwait.Poll(ctx, s.waiting, WorkerTaskKey(req.PackageID), wait, func() ([]TakenTask, bool, error) {
		tasks, err := s.tasks.Take(stay, req)
		if err != nil {
			return nil, true, err
		}
		ready := s.withInputs(stay, sender, tasks)
		return ready, len(ready) > 0, nil
	})
	if ctx.Err() != nil {
		s.GiveBack(stay, sender, taken)
		return nil, req.Lease, ctx.Err()
	}
	return taken, req.Lease, err
}

func (s *WorkerTaskService) lease(asked time.Duration) time.Duration {
	if asked <= 0 {
		asked = s.options.Lease
	}
	return min(max(asked, minTaskLease), maxTaskLease)
}

// GiveBack returns tasks that never reached the worker.
func (s *WorkerTaskService) GiveBack(ctx context.Context, sender workertask.Sender, tasks []TakenTask) {
	for _, task := range tasks {
		if err := s.Release(ctx, sender, task.Task, task.Lease); err != nil {
			log.Warn().Err(err).Int64("task", task.ID).Msg("failed to give a worker task back")
		}
	}
}

// withInputs reads the inputs. A step whose secret no longer exists fails here. A task whose input
// cannot be read now stays leased, so it is tried again when the lease ends.
func (s *WorkerTaskService) withInputs(ctx context.Context, sender workertask.Sender, tasks []*workertask.Task) []TakenTask {
	taken := make([]TakenTask, 0, len(tasks))
	for _, task := range tasks {
		input, err := s.revealedInput(ctx, task)
		switch {
		case err == nil:
			taken = append(taken, TakenTask{Task: task, Input: input})
		case errors.Is(err, secrets.ErrSecretNotFound):
			failed := TaskResult{Output: taskError(err.Error())}
			if err := s.Finish(ctx, sender, task, task.Lease, failed); err != nil {
				log.Error().Err(err).Int64("task", task.ID).Msg("failed to fail a worker task without its secret")
			}
		default:
			log.Error().Err(err).Int64("task", task.ID).Msg("failed to read the input of a worker task")
		}
	}
	return taken
}

func (s *WorkerTaskService) input(ctx context.Context, task *workertask.Task) (*workertask.Input, error) {
	data, err := s.objects.Get(ctx, task.InputRef)
	if err != nil {
		return nil, err
	}
	var input workertask.Input
	return &input, json.Unmarshal(data, &input)
}

func (s *WorkerTaskService) revealedInput(ctx context.Context, task *workertask.Task) (map[string]any, error) {
	input, err := s.input(ctx, task)
	if err != nil {
		return nil, err
	}
	environment := task.Environment
	if environment == "" {
		environment = s.environment
	}
	task.StepKey = cmp.Or(input.StepKey, task.ExecID.String())
	resolver := secrets.NewResolver(s.secrets, environment)
	return input.Reveal(func(name string) (string, error) {
		value, err := resolver.Resolve(ctx, task.WorkflowID.String(), name)
		return value.Reveal(), err
	})
}

// Find returns a task, or workertask.ErrNotFound.
func (s *WorkerTaskService) Find(ctx context.Context, id int64) (*workertask.Task, error) {
	return s.tasks.Find(ctx, id)
}

// Renew makes the lease of a task last longer and returns its end.
func (s *WorkerTaskService) Renew(ctx context.Context, task *workertask.Task, lease string, asked time.Duration) (time.Time, error) {
	return s.tasks.Renew(ctx, task.ID, lease, s.lease(asked))
}

// Release gives a task back, for another worker to take at once.
func (s *WorkerTaskService) Release(ctx context.Context, sender workertask.Sender, task *workertask.Task, lease string) error {
	if err := s.tasks.Release(ctx, task.ID, lease); err != nil {
		return err
	}
	s.free(sender, task.PackageID)
	return nil
}

// Finish hands the result of a worker to the workflow. The same result twice counts once.
func (s *WorkerTaskService) Finish(ctx context.Context, sender workertask.Sender, task *workertask.Task, lease string, result TaskResult) error {
	if result.Output.Status == "" {
		result.Output.Status = workflow.FunctionSuccess
	}
	if result.Output.Status != workflow.FunctionSuccess && result.Output.Status != workflow.FunctionError {
		return ErrTaskOutput
	}
	if len(result.Files) > 0 {
		if err := s.saveFiles(ctx, task, lease, result.Files); err != nil {
			return err
		}
	}
	sig, err := signals.NewWorkerResult(task, result.Output)
	if err != nil {
		return err
	}
	stored, err := s.tasks.Finish(ctx, task.ID, lease, sig)
	if err != nil || !stored {
		return err
	}
	_, err = ForwardSignal(sender, s.signals, sig)
	return err
}

// saveFiles stores the files of a result under the keys that the input of the step named. A worker
// cannot choose another key, or it could replace a file of another workflow.
func (s *WorkerTaskService) saveFiles(ctx context.Context, task *workertask.Task, lease string, outputs []transport.OutputFile) error {
	if task.Lease != lease {
		return workertask.ErrLeaseLost
	}
	if !task.AcceptsFiles {
		return fmt.Errorf("%w: an agent asked for this step, and its tools save no files", ErrTaskFile)
	}
	input, err := s.input(ctx, task)
	if err != nil {
		return fmt.Errorf("read the input of the task: %w", err)
	}
	for _, f := range outputs {
		if !input.Has(f.File) {
			return fmt.Errorf("%w: %q is not in the input of the step", ErrTaskFile, f.File)
		}
	}
	// Keeps the task while the files are stored.
	if _, err := s.tasks.Renew(ctx, task.ID, lease, s.lease(0)); err != nil {
		// The answer may be a repeated one: Finish tells it from a late one.
		return ignoreLeaseLost(err)
	}
	for _, f := range outputs {
		if _, err := s.files.Put(ctx, f.File, f.Content); err != nil {
			return fmt.Errorf("%w: %q: %w", ErrTaskFile, f.File, err)
		}
	}
	return nil
}

func ignoreLeaseLost(err error) error {
	if errors.Is(err, workertask.ErrLeaseLost) {
		return nil
	}
	return err
}

// FailOverdue fails the steps that no worker took in time, or that every worker left unfinished. It
// returns how many.
func (s *WorkerTaskService) FailOverdue(ctx context.Context, sender workertask.Sender) (int, error) {
	overdue, err := s.tasks.FailOverdue(ctx, workertask.Overdue{
		WaitedFor: s.options.TakeTimeout, MaxDeliveries: s.options.MaxDeliveries, Limit: overdueBatch,
	}, func(task *workertask.Task) (*signals.Signal, error) {
		return signals.NewWorkerResult(task, taskError(s.overdueReason(task)))
	})
	if err != nil {
		return 0, err
	}
	for _, sig := range overdue {
		if _, sendErr := ForwardSignal(sender, s.signals, sig); sendErr != nil {
			err = errors.Join(err, sendErr)
		}
	}
	return len(overdue), err
}

func (s *WorkerTaskService) overdueReason(task *workertask.Task) string {
	name := task.PackageID + "/" + task.FunctionID
	if task.Deliveries >= s.options.MaxDeliveries {
		return fmt.Sprintf("%d worker(s) took %s and stopped before the result", task.Deliveries, name)
	}
	return fmt.Sprintf("no worker took %s in %s", name, s.options.TakeTimeout)
}

func taskError(message string) workflow.FunctionOutput {
	return workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": message})
}

// Drop removes the unfinished tasks of some steps, so that no worker does them for nothing.
func (s *WorkerTaskService) Drop(ctx context.Context, workflowID workflow.ID, execIDs ...workflow.ExecID) error {
	if len(execIDs) == 0 {
		return nil
	}
	return s.tasks.Drop(ctx, workflowID, execIDs...)
}

// Withdraw removes the tasks of a workflow that no worker ever took, and returns their steps. Those
// steps did nothing.
func (s *WorkerTaskService) Withdraw(ctx context.Context, workflowID workflow.ID) ([]workflow.ExecID, error) {
	return s.tasks.Withdraw(ctx, workflowID)
}
