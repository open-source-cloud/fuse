package actors

import (
	"errors"
	"fmt"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ConcurrencyQueueFactory is the factory for the ConcurrencyQueue.
type ConcurrencyQueueFactory ActorFactory[*ConcurrencyQueue]

// NewConcurrencyQueueFactory creates the factory.
func NewConcurrencyQueueFactory(
	cfg *config.Config,
	slots repositories.SlotRepository,
	debounces repositories.DebounceRepository,
	graphs repositories.GraphRepository,
	tracker *activity.Tracker,
) *ConcurrencyQueueFactory {
	return &ConcurrencyQueueFactory{
		Factory: func() gen.ProcessBehavior {
			return &ConcurrencyQueue{config: cfg, slots: slots, debounces: debounces, graphs: graphs, tracker: tracker}
		},
	}
}

type (
	concurrencyQueueTickMsg struct{}
	// concurrencyQueueNowMsg says that a slot was freed or a workflow entered the queue here.
	concurrencyQueueNowMsg struct{}
	// debounceWaitsMsg says that a workflow waits here for the end of its debounce.
	debounceWaitsMsg struct{}
)

// ConcurrencyQueue starts the workflows that wait for a concurrency slot, in the order of
// their turns in each group (ADR-0084), and those whose debounce is over (ADR-0094). Every replica runs one, and the database decides which replica gets a workflow.
type ConcurrencyQueue struct {
	act.Actor

	config    *config.Config
	slots     repositories.SlotRepository
	debounces repositories.DebounceRepository
	graphs    repositories.GraphRepository
	tracker   *activity.Tracker

	lastRound time.Time
	waiting   bool // the last round left workflows in the queue
	// debouncing says that some debounce may be open.
	debouncing bool
}

// Init schedules the first round. It looks once at what an earlier run left in the queue.
func (a *ConcurrencyQueue) Init(_ ...any) error {
	a.Log().Info("starting concurrency queue (poll: %s)", a.pollInterval())
	a.waiting, a.debouncing = true, true
	if _, err := a.SendAfter(a.PID(), concurrencyQueueTickMsg{}, a.pollInterval()); err != nil {
		return fmt.Errorf("failed to schedule the concurrency queue: %w", err)
	}
	return nil
}

// HandleMessage gives out free slots and schedules the next round.
func (a *ConcurrencyQueue) HandleMessage(_ gen.PID, message any) error {
	switch message.(type) {
	case concurrencyQueueNowMsg:
		a.round()
	case debounceWaitsMsg:
		a.debouncing = true
	case concurrencyQueueTickMsg:
		if a.due(a.debouncing) {
			a.closeDebounces()
		}
		if a.due(a.waiting) {
			a.round()
		}
		if _, err := a.SendAfter(a.PID(), concurrencyQueueTickMsg{}, a.pollInterval()); err != nil {
			a.Log().Error("failed to reschedule the concurrency queue: %s", err)
		}
	default:
		a.Log().Warning("unknown message type: %T", message)
	}
	return nil
}

// due keeps an engine without work from polling the database. With HA, the queue may hold
// workflows of a replica that died, so it is read whenever the engine is not idle (ADR-0051).
func (a *ConcurrencyQueue) due(waiting bool) bool {
	if a.config.HA.Enabled {
		return !a.tracker.Skip(a.lastRound)
	}
	return waiting
}

// closeDebounces starts the workflows whose debounce is over.
func (a *ConcurrencyQueue) closeDebounces() {
	closed, err := a.debounces.Close(resolveNodeID(a.config))
	for _, wf := range closed {
		msg := admittedWorkflow{schemaID: wf.SchemaID, workflowID: workflow.ID(wf.WorkflowID)}
		if sendErr := a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg); sendErr != nil {
			a.Log().Error("failed to start workflow %s after its debounce: %s", wf.WorkflowID, sendErr)
		}
	}
	if err != nil {
		a.Log().Error("failed to close the debounces that are over: %s", err)
		return
	}
	if a.config.HA.Enabled {
		return // it looks again anyway
	}
	if a.debouncing, err = a.debounces.AnyOpen(); err != nil {
		a.Log().Error("failed to read the open debounces: %s", err)
		a.debouncing = true
	}
}

func (a *ConcurrencyQueue) round() {
	a.lastRound = time.Now()
	schemas, err := a.slots.SchemasWaiting()
	if err != nil {
		a.Log().Error("failed to read the concurrency queue: %s", err)
		a.waiting = true
		return
	}
	a.waiting = len(schemas) > 0
	for _, schemaID := range schemas {
		a.admit(schemaID)
	}
}

func (a *ConcurrencyQueue) admit(schemaID string) {
	graph, err := repositories.FindGraphForExecution(a.graphs, schemaID)
	if err != nil {
		if !errors.Is(err, repositories.ErrGraphNotFound) {
			a.Log().Error("failed to read the concurrency limit of schema %s: %s", schemaID, err)
		}
		return
	}
	limit := 0 // the schema has no limit any more
	if c := graph.Schema().Concurrency; c != nil {
		limit = c.Limit
	}
	for {
		ids, err := a.slots.Admit(resolveNodeID(a.config), schemaID, limit)
		for _, id := range ids {
			msg := admittedWorkflow{schemaID: schemaID, workflowID: workflow.ID(id)}
			if sendErr := a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg); sendErr != nil {
				a.Log().Error("failed to start workflow %s from the queue: %s", id, sendErr)
			}
		}
		if err != nil {
			a.Log().Error("failed to give out concurrency slots of schema %s: %s", schemaID, err)
			return
		}
		if len(ids) == 0 {
			return
		}
	}
}

func (a *ConcurrencyQueue) pollInterval() time.Duration {
	if a.config.Concurrency.PollInterval <= 0 {
		return time.Second
	}
	return a.config.Concurrency.PollInterval
}
