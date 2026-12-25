package actors

import (
	"fmt"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// replayTick is how often the runner starts replays while a batch is running.
	replayTick = time.Second
	// replayIdleTick is how often it looks for batches that other nodes received.
	replayIdleTick = 15 * time.Second
)

// ReplayRunnerFactory is the factory for the ReplayRunner.
type ReplayRunnerFactory ActorFactory[*ReplayRunner]

// NewReplayRunnerFactory creates the factory.
func NewReplayRunnerFactory(
	cfg *config.Config,
	repo repositories.ReplayRepository,
	replays services.ReplayService,
	tracker *activity.Tracker,
) *ReplayRunnerFactory {
	return &ReplayRunnerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ReplayRunner{maxRunning: cfg.Replay.Concurrency, repo: repo, replays: replays, tracker: tracker}
		},
	}
}

type replayTickMsg struct{}

// ReplayRunner starts the replays of batches, a few at a time (ADR-0080). It runs on every node:
// the repository makes sure that the nodes share the limit and never start the same one.
type ReplayRunner struct {
	act.Actor

	maxRunning int
	repo       repositories.ReplayRepository
	replays    services.ReplayService
	tracker    *activity.Tracker

	lastLook time.Time
}

// Init schedules the first look for batches.
func (a *ReplayRunner) Init(_ ...any) error {
	if _, err := a.SendAfter(a.PID(), replayTickMsg{}, replayTick); err != nil {
		return fmt.Errorf("failed to schedule replays: %w", err)
	}
	return nil
}

// HandleMessage starts the replays that may run now.
func (a *ReplayRunner) HandleMessage(_ gen.PID, message any) error {
	switch msg := message.(type) {
	case replayTickMsg:
		next := replayIdleTick
		if !a.tracker.Skip(a.lastLook) && a.run() {
			next = replayTick
		}
		if _, err := a.SendAfter(a.PID(), replayTickMsg{}, next); err != nil {
			a.Log().Error("failed to reschedule replays: %s", err)
		}
	case messaging.Message:
		if msg.Type == messaging.RunReplays {
			a.run()
		}
	default:
		a.Log().Warning("unknown message type: %T", message)
	}
	return nil
}

// run reports whether a batch is running.
func (a *ReplayRunner) run() bool {
	a.lastLook = time.Now()
	batches, err := a.repo.FindRunningBatches()
	if err != nil {
		a.Log().Error("failed to find running replay batches: %s", err)
		return false
	}
	for _, batch := range batches {
		items, err := a.repo.ClaimItems(batch.ID, a.maxRunning)
		if err != nil {
			a.Log().Error("failed to claim replays of batch %s: %s", batch.ID, err)
			continue
		}
		for _, item := range items {
			a.start(batch, item)
		}
	}
	return len(batches) > 0
}

func (a *ReplayRunner) start(batch repositories.ReplayBatch, item repositories.ReplayItem) {
	replay, err := a.replays.StartItem(batch, item)
	if err != nil {
		a.Log().Error("failed to replay workflow %s of batch %s: %s", item.SourceWorkflowID, batch.ID, err)
	}
	if replay == nil {
		return
	}
	trigger := messaging.NewTriggerWorkflowMessage(replay.SchemaID, workflow.ID(item.WorkflowID))
	if err := a.Send(gen.Atom(actornames.WorkflowSupervisorName), trigger); err != nil {
		a.Log().Error("failed to start replay %s, it waits for recovery: %s", item.WorkflowID, err)
	}
}
