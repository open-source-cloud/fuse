package actors

import (
	"context"
	"fmt"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/services"
)

const workerTaskWatchInterval = 5 * time.Second

// WorkerTaskWatchFactory is the factory for the WorkerTaskWatch.
type WorkerTaskWatchFactory ActorFactory[*WorkerTaskWatch]

// NewWorkerTaskWatchFactory creates the factory.
func NewWorkerTaskWatchFactory(tasks *services.WorkerTaskService, tracker *activity.Tracker) *WorkerTaskWatchFactory {
	return &WorkerTaskWatchFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkerTaskWatch{tasks: tasks, tracker: tracker}
		},
	}
}

type workerTaskWatchMsg struct{}

// WorkerTaskWatch fails the steps that no worker takes in time, and those that every worker left
// unfinished (ADR-0097). Every replica runs one, and the database lets each step fail once.
type WorkerTaskWatch struct {
	act.Actor

	tasks   *services.WorkerTaskService
	tracker *activity.Tracker
}

// Init schedules the first look.
func (a *WorkerTaskWatch) Init(_ ...any) error {
	if _, err := a.SendAfter(a.PID(), workerTaskWatchMsg{}, workerTaskWatchInterval); err != nil {
		return fmt.Errorf("failed to schedule the worker task watch: %w", err)
	}
	return nil
}

// HandleMessage looks for such steps and schedules the next look.
func (a *WorkerTaskWatch) HandleMessage(_ gen.PID, message any) error {
	if _, ok := message.(workerTaskWatchMsg); !ok {
		a.Log().Warning("unknown message type: %T", message)
		return nil
	}
	// A step only waits while its workflow runs, on this replica or on another that looks too.
	if a.tracker.Running() > 0 {
		failed, err := a.tasks.FailOverdue(context.Background(), a)
		if err != nil {
			a.Log().Error("failed to look for steps that no worker finishes: %s", err)
		}
		if failed > 0 {
			a.Log().Warning("%d step(s) failed because no worker finished them", failed)
		}
	}
	if _, err := a.SendAfter(a.PID(), workerTaskWatchMsg{}, workerTaskWatchInterval); err != nil {
		a.Log().Error("failed to reschedule the worker task watch: %s", err)
	}
	return nil
}
