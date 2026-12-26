package actors

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/condition"
	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	eventRoutesResync = 30 * time.Second
	// maxEventDepth stops workflows that start each other in a circle.
	maxEventDepth = 10
)

type eventResync struct{}

// EventTriggerFactory is a factory for creating EventTrigger actors
type EventTriggerFactory ActorFactory[*EventTrigger]

// NewEventTriggerFactory creates a new EventTriggerFactory
func NewEventTriggerFactory(cfg *config.Config, graphService services.GraphService, acceptor services.WorkflowAcceptor, eventBus events.EventBus, idempotencyStore idempotency.Store, tracker *activity.Tracker) *EventTriggerFactory {
	return &EventTriggerFactory{
		Factory: func() gen.ProcessBehavior {
			return &EventTrigger{
				router:  newEventRouter(graphService, acceptor, eventBus, idempotencyStore, cfg.Idempotency.EventTTL),
				tracker: tracker,
			}
		},
	}
}

// EventTrigger starts the workflows whose trigger is of type "event" when the run of another one ends.
// The replica where that run ended is the one that starts them (ADR-0113).
type EventTrigger struct {
	act.Actor

	router   *eventRouter
	tracker  *activity.Tracker
	lastSync time.Time
}

// Init subscribes the schemas saved so far
func (a *EventTrigger) Init(_ ...any) error {
	// The events arrive in goroutines of the bus, where a process that sleeps cannot send by itself.
	a.router.send = func(msg messaging.Message) error {
		return a.Node().Send(gen.Atom(actornames.WorkflowSupervisorName), msg)
	}
	a.router.log = a.Log()
	a.lastSync = time.Now()
	if err := a.router.sync(); err != nil {
		a.Log().Error("event trigger: failed to load schemas: %s", err)
	}
	a.scheduleResync()
	a.Log().Info("event trigger started with %d subscriptions", len(a.router.routes))
	return nil
}

func (a *EventTrigger) scheduleResync() {
	if _, err := a.SendAfter(a.PID(), eventResync{}, eventRoutesResync); err != nil {
		a.Log().Warning("event trigger: failed to schedule resync: %s", err)
	}
}

// HandleMessage reads the schemas again, so the ones saved after startup are picked up
func (a *EventTrigger) HandleMessage(_ gen.PID, message any) error {
	if _, ok := message.(eventResync); ok {
		if !a.tracker.Skip(a.lastSync) {
			a.lastSync = time.Now()
			if err := a.router.sync(); err != nil {
				a.Log().Warning("event trigger: failed to resync: %s", err)
			}
		}
		a.scheduleResync()
	}
	return nil
}

// Terminate unsubscribes from all events
func (a *EventTrigger) Terminate(reason error) {
	a.router.stopAll()
	a.Log().Info("event trigger terminated: %s", reason)
}

type (
	eventLog interface {
		Debug(format string, args ...any)
		Info(format string, args ...any)
		Warning(format string, args ...any)
		Error(format string, args ...any)
	}

	// eventRoute is the subscription of one schema.
	eventRoute struct {
		eventType    string
		subscription events.SubscriptionID
	}

	// eventRouter matches events with schemas and starts the workflows. Only the actor uses routes;
	// start runs in goroutines of the bus.
	eventRouter struct {
		schemas        triggerSchemas // used by sync only
		graphs         services.GraphService
		acceptor       services.WorkflowAcceptor
		bus            events.EventBus
		idempotency    idempotency.Store
		idempotencyTTL time.Duration
		send           func(messaging.Message) error
		log            eventLog
		routes         map[string]eventRoute // by schema id
	}
)

func newEventRouter(graphs services.GraphService, acceptor services.WorkflowAcceptor, bus events.EventBus, store idempotency.Store, ttl time.Duration) *eventRouter {
	return &eventRouter{
		schemas: triggerSchemas{graphs: graphs}, graphs: graphs, acceptor: acceptor, bus: bus,
		idempotency: store, idempotencyTTL: ttl, routes: map[string]eventRoute{},
	}
}

// sync subscribes the schemas that have an event trigger now and drops the others. A schema that cannot
// be read now keeps its subscription.
func (r *eventRouter) sync() error {
	found := map[string]bool{}
	err := r.schemas.each(r.log.Warning, func(graph *internalworkflow.Graph) {
		if cfg := eventConfigOf(graph); cfg != nil {
			found[graph.ID()] = true
			r.subscribe(graph.ID(), cfg.EventType)
		}
	}, func(schemaID string) { found[schemaID] = true })
	if err != nil {
		return err
	}
	for _, schemaID := range slices.Collect(maps.Keys(r.routes)) {
		if !found[schemaID] {
			r.unsubscribe(schemaID)
		}
	}
	return nil
}

func (r *eventRouter) subscribe(schemaID, eventType string) {
	if route, ok := r.routes[schemaID]; ok {
		if route.eventType == eventType {
			return
		}
		r.unsubscribe(schemaID)
	}
	id, err := r.bus.Subscribe(eventType, func(event events.Event) error {
		r.start(schemaID, event)
		return nil
	})
	if err != nil {
		r.log.Error("failed to subscribe to event %s for schema %s: %s", eventType, schemaID, err)
		return
	}
	r.routes[schemaID] = eventRoute{eventType: eventType, subscription: id}
}

func (r *eventRouter) unsubscribe(schemaID string) {
	_ = r.bus.Unsubscribe(r.routes[schemaID].subscription)
	delete(r.routes, schemaID)
}

func (r *eventRouter) stopAll() {
	for _, schemaID := range slices.Collect(maps.Keys(r.routes)) {
		r.unsubscribe(schemaID)
	}
}

func eventConfigOf(graph *internalworkflow.Graph) *internalworkflow.EventConfig {
	trigger := graph.Schema().TriggerConfig
	if trigger == nil || trigger.Type != internalworkflow.TriggerEvent {
		return nil
	}
	return trigger.Event
}

// start starts a workflow of the schema when the event is one it waits for.
func (r *eventRouter) start(schemaID string, event events.Event) {
	// The subscription can be older than the last change of the schema, so the trigger is read again.
	graph, err := r.graphs.FindByID(schemaID)
	if err != nil {
		r.log.Error("event %s of %s starts nothing: schema %s could not be read: %s", event.Type, event.Source, schemaID, err)
		return
	}
	cfg := eventConfigOf(graph)
	if cfg == nil || cfg.EventType != event.Type || graph.Disabled() != nil {
		return
	}
	input, ok := r.inputFor(schemaID, cfg, event)
	if !ok {
		return
	}

	workflowID := workflow.NewID()
	key := buildEventIdempotencyKey(schemaID, event)
	if existingID, existed := r.idempotency.CheckAndSet(key, workflowID.String(), r.idempotencyTTL); existed {
		r.log.Debug("event trigger for schema %s already claimed by workflow %s, skipping", schemaID, existingID)
		return
	}
	if err := r.acceptor.Accept(schemaID, workflowID, input, cfg.Environment); err != nil {
		// Nobody waits for an answer here, so the workflow handler keeps trying to save it.
		r.log.Error("event trigger failed to save workflow %s of schema %s: %s", workflowID, schemaID, err)
	}
	if err := r.send(messaging.NewTriggerWorkflowWithInputAndEnvMessage(schemaID, workflowID, input, cfg.Environment)); err != nil {
		r.log.Error("event trigger failed to send for schema %s: %s", schemaID, err)
		return
	}
	r.log.Info("event %s triggered workflow %s for schema %s", event.Type, workflowID, schemaID)
}

// inputFor returns what a workflow of the schema gets from the event, and whether the event is for it.
func (r *eventRouter) inputFor(schemaID string, cfg *internalworkflow.EventConfig, event events.Event) (map[string]any, bool) {
	from, _ := event.Data["schemaId"].(string)
	if from == schemaID {
		return nil, false // it would start itself without end
	}
	named := len(cfg.Workflows) > 0
	if named && !slices.Contains(cfg.Workflows, from) {
		return nil, false
	}
	// One event goes to several workflows, so none of them may change it.
	input := maps.Clone(event.Data)
	if !named {
		for _, field := range eventDetails {
			delete(input, field)
		}
	}
	if cfg.Filter != "" {
		matches, err := evaluateFilter(cfg.Filter, input)
		if err != nil {
			r.log.Warning("event filter evaluation failed for schema %s: %s", schemaID, err)
		}
		if err != nil || !matches {
			return nil, false
		}
	}
	if depth, _ := event.Data[eventDepth].(int); depth > maxEventDepth {
		r.log.Error("the end of workflow %s starts nothing of schema %s: %d workflows in a row started each other, which looks like a circle", event.Source, schemaID, maxEventDepth)
		return nil, false
	}
	return input, true
}

// buildEventIdempotencyKey creates a deterministic key from event properties.
// Uses the event source (the run that ended, and where) + type + schema target.
func buildEventIdempotencyKey(schemaID string, event events.Event) string {
	// Hash the event data to handle varying payloads
	dataJSON, _ := json.Marshal(event.Data)
	dataHash := fmt.Sprintf("%x", sha256.Sum256(dataJSON))[:16]
	return fmt.Sprintf("evt:%s:%s:%s:%s", schemaID, event.Type, event.Source, dataHash)
}

func evaluateFilter(filter string, data map[string]any) (bool, error) {
	return condition.EvalBool(filter, data)
}
