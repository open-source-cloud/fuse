package testset

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/pkg/uuid"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"
)

const (
	heartbeatEvery = 10 * time.Second
	// staleAfter is how long without a heartbeat it takes for another process to continue a run.
	staleAfter = time.Minute
	// maxInProcess is how many examples of all runs one process runs at the same time.
	maxInProcess = 20
	// maxErrorLength is how much of an error is stored.
	maxErrorLength = 2000
)

var (
	// errInterrupted ends the work on a run that was cancelled, deleted or taken by another process.
	errInterrupted = errors.New("the run is no longer here")
	errStopping    = errors.New("the process is stopping")
)

// Activity tells the engine that it is busy, so an idle engine does not go to sleep during a run.
type Activity interface {
	WorkflowStarted()
	WorkflowStopped()
}

// runner executes the runs this process owns. A run survives the process: its results are stored one by
// one, and another process continues from the examples without one.
type runner struct {
	service  *Service
	activity Activity
	owner    string
	slots    chan struct{}

	mu      sync.Mutex
	stopped bool
	active  map[string]context.CancelCauseFunc
	wg      sync.WaitGroup
	done    chan struct{}
}

func newRunner(s *Service, activity Activity) *runner {
	return &runner{
		service: s, activity: activity, owner: uuid.V7(),
		slots: make(chan struct{}, maxInProcess), active: map[string]context.CancelCauseFunc{}, done: make(chan struct{}),
	}
}

func (r *runner) start() {
	r.wg.Go(func() {
		r.resume()
		// The runs of a process that died just before this start look alive until their heartbeat is old.
		select {
		case <-time.After(staleAfter + heartbeatEvery/2):
			r.resume()
		case <-r.done:
		}
	})
}

func (r *runner) resume() {
	ids, err := r.service.store.UnownedRuns(now().Add(-staleAfter))
	if err != nil {
		log.Error().Err(err).Msg("failed to look for test runs to resume")
		return
	}
	for _, id := range ids {
		if err := r.take(id); err != nil {
			log.Error().Err(err).Str("testRun", id).Msg("failed to resume a test run")
		}
	}
}

// take runs a test run here, unless a process is already on it.
func (r *runner) take(runID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped || r.active[runID] != nil {
		return nil
	}
	at := now()
	claimed, err := r.service.store.ClaimRun(runID, r.owner, at, at.Add(-staleAfter))
	if err != nil || !claimed {
		return err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	r.active[runID] = cancel
	r.activity.WorkflowStarted()
	r.wg.Go(func() {
		defer func() {
			r.mu.Lock()
			delete(r.active, runID)
			r.mu.Unlock()
			cancel(nil)
			r.activity.WorkflowStopped()
		}()
		r.execute(ctx, cancel, runID)
	})
	return nil
}

// interrupt stops the work on a run in this process.
func (r *runner) interrupt(runID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cancel := r.active[runID]; cancel != nil {
		cancel(errInterrupted)
	}
}

func (r *runner) stop(ctx context.Context) error {
	r.mu.Lock()
	if !r.stopped {
		r.stopped = true
		close(r.done)
	}
	for _, cancel := range r.active {
		cancel(errStopping)
	}
	r.mu.Unlock()
	finished := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *runner) execute(ctx context.Context, cancel context.CancelCauseFunc, runID string) {
	store, logger := r.service.store, log.With().Str("testRun", runID).Logger()
	go r.heartbeat(ctx, cancel, runID)

	err := r.examples(ctx, runID)
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errStopping):
		err = store.ReleaseRun(runID, r.owner)
	case cause != nil:
		err = nil
	default:
		status, message := RunFinished, ""
		if err != nil {
			status, message = RunFailed, storable(err.Error(), maxErrorLength)
		}
		_, err = store.FinishRun(runID, r.owner, status, message, now())
	}
	if err != nil {
		logger.Error().Err(err).Msg("failed to end a test run")
	}
}

func (r *runner) heartbeat(ctx context.Context, cancel context.CancelCauseFunc, runID string) {
	ticker := time.NewTicker(heartbeatEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			mine, err := r.service.store.Heartbeat(runID, r.owner, now())
			if err != nil {
				log.Warn().Err(err).Str("testRun", runID).Msg("heartbeat of a test run failed")
			} else if !mine {
				cancel(errInterrupted)
			}
		}
	}
}

// examples tries the examples of a run that have no result yet. The error ends the run as failed.
func (r *runner) examples(ctx context.Context, runID string) error {
	s := r.service
	run, err := s.store.FindRun(runID)
	if err != nil {
		return err
	}
	p, err := s.plan(ctx, run)
	if err != nil {
		return err
	}
	base, err := s.exec.build(&p.Schema)
	if err != nil {
		return err
	}
	results, err := s.store.ListResults(runID)
	if err != nil {
		return err
	}
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(p.Concurrency)
	for _, pending := range results {
		if pending.Status != ResultPending {
			continue
		}
		g.Go(func() error {
			select {
			case r.slots <- struct{}{}:
				defer func() { <-r.slots }()
			case <-ctx.Done():
				return ctx.Err()
			}
			example, err := s.example(ctx, run.TestSetID, pending.Example)
			if err != nil {
				return err
			}
			result, info, err := s.exec.run(ctx, p, base, example)
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err() // cut short, so the result says nothing
			}
			return s.saveResult(ctx, run, pending, result, info)
		})
	}
	return g.Wait()
}

func (s *Service) saveResult(ctx context.Context, run *Run, pending, result *Result, info *detail) error {
	result.Position, result.Example = pending.Position, pending.Example
	result.Error = storable(result.Error, maxErrorLength)
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	if result.DetailHash, err = s.putRaw(ctx, run.TestSetID, raw); err != nil {
		return err
	}
	_, err = s.store.SaveResult(run.ID, result)
	return err
}
