package fuse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"sync"
	"time"
)

const (
	defaultWorkerLease    = time.Minute
	defaultWorkerWait     = 20 * time.Second
	defaultWorkerShutdown = 30 * time.Second
	firstWorkerPause      = 500 * time.Millisecond
	longestWorkerPause    = 30 * time.Second
	workerCleanupTime     = 5 * time.Second
	maxWorkerNameLength   = 128
	maxWorkerTasks        = 100
)

var (
	errNoWorkerHandlers = errors.New("fuse: the worker handles no function")
	errLeaseLost        = errors.New("fuse: another worker has the step, or nobody waits for it any more")
	errWorkerStopping   = errors.New("fuse: the worker is stopping")
)

type (
	// WorkerOptions configures a Worker. The zero value works.
	WorkerOptions struct {
		// Concurrency is how many steps the worker does at once: 1 when not set, 100 at most.
		Concurrency int
		// Lease is how long the engine waits for a sign of life before it gives a step to another
		// worker: 1 minute when not set, from 1 second to 1 hour. The worker sends one three times per
		// lease, so a step may take much longer than this.
		Lease time.Duration
		// ShutdownTimeout is how long the steps in progress may go on after the context of Run ends: 30
		// seconds when not set.
		ShutdownTimeout time.Duration
		// Name tells workers apart in the engine: the host name when not set.
		Name string
		// Logger gets what goes wrong: slog.Default when not set. It never gets inputs or outputs.
		Logger *slog.Logger
	}

	// WorkerHandler does one step and returns its output. An error fails the step, and the engine
	// then follows the retry policy of the node. ctx ends when the result does not matter any more.
	//
	// A step can be done twice, as when the machine stops before the result is sent. Use the ExecID of
	// the task as a key when that would do harm.
	WorkerHandler func(ctx context.Context, task *Task) (map[string]any, error)

	// Task is a step for a WorkerHandler.
	Task struct {
		WorkerTask
		files []WorkerResultFile
	}

	// Worker takes the steps of one package from the engine and does them. The program needs to reach
	// the engine, and the engine never calls the program.
	Worker struct {
		client    *Client
		packageID string
		options   WorkerOptions
		handlers  map[string]WorkerHandler
	}
)

// SaveFile returns a file with the result. The input of the step must have the file key.
func (t *Task) SaveFile(file string, content []byte) {
	t.files = append(t.files, WorkerResultFile{File: file, ContentBase64: content})
}

// NewWorker creates a worker for a package whose functions have the transport TransportPull.
func (c *Client) NewWorker(packageID string, options WorkerOptions) *Worker {
	options.Concurrency = min(max(options.Concurrency, 1), maxWorkerTasks)
	if options.Lease <= 0 {
		options.Lease = defaultWorkerLease
	}
	if options.ShutdownTimeout <= 0 {
		options.ShutdownTimeout = defaultWorkerShutdown
	}
	if options.Name == "" {
		options.Name, _ = os.Hostname()
	}
	options.Name = options.Name[:min(len(options.Name), maxWorkerNameLength)]
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	return &Worker{client: c, packageID: packageID, options: options, handlers: make(map[string]WorkerHandler)}
}

// Handle sets what does the steps of a function. Call it before Run.
func (w *Worker) Handle(functionID string, handler WorkerHandler) {
	w.handlers[functionID] = handler
}

// Run takes steps and does them until ctx ends, and then waits for the ones in progress. It goes on
// when the engine cannot be reached. It returns an error when the engine refuses the worker, as with a
// wrong API key, and nil when ctx ended.
func (w *Worker) Run(ctx context.Context) error {
	if len(w.handlers) == 0 {
		return errNoWorkerHandlers
	}
	// Steps outlive ctx by the shutdown timeout.
	steps, stop := context.WithCancelCause(context.WithoutCancel(ctx))
	defer stop(nil)
	slots := make(chan struct{}, w.options.Concurrency)
	var running sync.WaitGroup
	err := w.takeUntilDone(ctx, slots, func(task *Task, lease time.Duration) {
		running.Go(func() {
			defer func() { <-slots }()
			w.do(steps, task, lease)
		})
	})
	timer := time.AfterFunc(w.options.ShutdownTimeout, func() { stop(errWorkerStopping) })
	defer timer.Stop()
	running.Wait()
	return err
}

func (w *Worker) takeUntilDone(ctx context.Context, slots chan struct{}, start func(*Task, time.Duration)) error {
	pause := firstWorkerPause
	for {
		free := reserve(ctx, slots)
		if free == 0 {
			return nil
		}
		taken, err := w.client.TakeWorkerTasks(ctx, w.takeRequest(free))
		if err != nil {
			release(slots, free)
			switch {
			case ctx.Err() != nil:
				return nil
			case isRefused(err):
				return fmt.Errorf("fuse: the engine refused the worker: %w", err)
			}
			w.options.Logger.Warn("cannot take steps, trying again", "package", w.packageID, "error", err)
			if !sleep(ctx, pause) {
				return nil
			}
			pause = min(pause*2, longestWorkerPause)
			continue
		}
		pause = firstWorkerPause
		lease, err := time.ParseDuration(taken.Lease)
		if err != nil || lease <= 0 {
			lease = w.options.Lease
		}
		for i := range taken.Tasks {
			start(&Task{WorkerTask: taken.Tasks[i]}, lease)
		}
		release(slots, free-len(taken.Tasks))
	}
}

func (w *Worker) takeRequest(free int) TakeWorkerTasksRequest {
	wait := defaultWorkerWait
	if timeout := w.client.httpClient.Timeout; timeout > 0 {
		wait = min(wait, timeout*2/3)
	}
	return TakeWorkerTasksRequest{
		PackageID: w.packageID, FunctionIDs: slices.Sorted(maps.Keys(w.handlers)), Max: free,
		Wait: wait.String(), Lease: w.options.Lease.String(), Worker: w.options.Name,
	}
}

// reserve waits for a free slot and takes all that are free. It returns 0 when ctx ended.
func reserve(ctx context.Context, slots chan struct{}) int {
	if ctx.Err() != nil {
		return 0
	}
	select {
	case <-ctx.Done():
		return 0
	case slots <- struct{}{}:
	}
	for free := 1; ; free++ {
		select {
		case slots <- struct{}{}:
		default:
			return free
		}
	}
}

func release(slots chan struct{}, n int) {
	for range n {
		<-slots
	}
}

func isRefused(err error) bool {
	switch StatusCode(err) {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return true
	default:
		return false
	}
}

// sleep waits about d, so that many workers do not come back at once. It returns false when ctx ended.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d/2 + rand.N(d)) //nolint:gosec // spreads load, no secret
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// do does one step, keeps its lease meanwhile, and sends the result.
func (w *Worker) do(steps context.Context, task *Task, lease time.Duration) {
	ctx, lose := context.WithCancelCause(steps)
	var beats sync.WaitGroup
	beats.Go(func() { w.keep(ctx, task, lease, lose) })
	defer func() {
		lose(nil)
		beats.Wait()
	}()

	log := w.options.Logger.With("function", task.FunctionID, "workflow", task.WorkflowID, "exec", task.ExecID)
	output, err := w.call(ctx, task, log)
	if err == nil {
		err = w.deliver(ctx, task, WorkerResultRequest{Status: OutputSuccess, Data: output, Files: task.files})
		if err != nil && ctx.Err() == nil && !IsLeaseLost(err) {
			log.Error("the engine refused the result", "error", err)
			err = fmt.Errorf("the engine refused the result of the worker: %w", err)
		}
	}
	if err != nil && ctx.Err() == nil && !IsLeaseLost(err) {
		err = w.deliver(ctx, task, WorkerResultRequest{Status: OutputError, Data: map[string]any{"error": err.Error()}})
	}
	switch cause := context.Cause(ctx); {
	case err == nil:
	case errors.Is(cause, errWorkerStopping):
		log.Warn("the worker stops before the step ended and gives it back")
		w.giveBack(steps, task)
	case errors.Is(cause, errLeaseLost), IsLeaseLost(err):
		log.Warn("the result was not used: another worker has the step, or nobody waits for it any more")
	default:
		log.Error("the result could not be sent", "error", err)
	}
}

func (w *Worker) call(ctx context.Context, task *Task, log *slog.Logger) (output map[string]any, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Error("the handler panicked", "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("the worker panicked: %v", r)
		}
	}()
	handler, ok := w.handlers[task.FunctionID]
	if !ok {
		return nil, fmt.Errorf("the worker has no handler for %s", task.FunctionID)
	}
	return handler(ctx, task)
}

// keep renews the lease until ctx ends. It ends ctx when the step belongs to the worker no more.
func (w *Worker) keep(ctx context.Context, task *Task, lease time.Duration, lose context.CancelCauseFunc) {
	ticker := time.NewTicker(lease / 3)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		_, err := w.client.HeartbeatWorkerTask(ctx, task.TaskID, WorkerHeartbeatRequest{LeaseToken: task.LeaseToken, Lease: lease.String()})
		switch {
		case err == nil || ctx.Err() != nil:
		case IsLeaseLost(err) || IsNotFound(err):
			lose(errLeaseLost)
		default:
			w.options.Logger.Warn("cannot renew the lease of a step", "exec", task.ExecID, "error", err)
		}
	}
}

// deliver sends a result, again and again while the engine cannot be reached.
func (w *Worker) deliver(ctx context.Context, task *Task, result WorkerResultRequest) error {
	result.LeaseToken = task.LeaseToken
	for pause := firstWorkerPause; ; pause = min(pause*2, longestWorkerPause) {
		err := w.client.SendWorkerResult(ctx, task.TaskID, result)
		if !canRepeat(err) {
			return err
		}
		if !sleep(ctx, pause) {
			return err
		}
	}
}

// canRepeat reports whether the same request may work later.
func canRepeat(err error) bool {
	var notJSON *json.UnsupportedTypeError
	var notValue *json.UnsupportedValueError
	if err == nil || errors.As(err, &notJSON) || errors.As(err, &notValue) {
		return false
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return true
	}
	return apiErr.StatusCode >= http.StatusInternalServerError || apiErr.StatusCode == http.StatusTooManyRequests ||
		apiErr.StatusCode == http.StatusRequestTimeout
}

func (w *Worker) giveBack(steps context.Context, task *Task) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(steps), workerCleanupTime)
	defer cancel()
	err := w.client.ReleaseWorkerTask(ctx, task.TaskID, WorkerReleaseRequest{LeaseToken: task.LeaseToken})
	if err != nil && !IsLeaseLost(err) {
		w.options.Logger.Warn("cannot give a step back, another worker gets it when the lease ends", "exec", task.ExecID, "error", err)
	}
}
