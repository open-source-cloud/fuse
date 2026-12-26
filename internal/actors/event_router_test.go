package actors

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type acceptedRun struct {
	schemaID, environment string
	input                 map[string]any
}

type acceptorSpy struct {
	services.WorkflowAcceptor
	runs []acceptedRun
}

func (s *acceptorSpy) Accept(schemaID string, _ workflow.ID, input map[string]any, environment string) error {
	s.runs = append(s.runs, acceptedRun{schemaID: schemaID, environment: environment, input: input})
	return nil
}

func onEvent(cfg internalworkflow.EventConfig) *internalworkflow.TriggerConfig {
	return &internalworkflow.TriggerConfig{Type: internalworkflow.TriggerEvent, Event: &cfg}
}

// newTestRouter has the workflow "orders" with the given trigger, and runs events at once.
func newTestRouter(t *testing.T, trigger *internalworkflow.TriggerConfig) (*eventRouter, *unreadableGraphs, *acceptorSpy, *syncBus) {
	t.Helper()
	graphs, accepted, bus := savedTrigger(t, trigger), &acceptorSpy{}, &syncBus{handlers: map[events.SubscriptionID]busHandler{}}
	r := newEventRouter(graphs, accepted, bus, idempotency.NewMemoryStore(t.Context()), time.Hour)
	r.log = &subwfLog{}
	r.send = func(messaging.Message) error { return nil }
	require.NoError(t, r.sync())
	return r, graphs, accepted, bus
}

type busHandler struct {
	eventType string
	handle    events.EventHandler
}

// syncBus is an event bus that calls its handlers before Publish returns.
type syncBus struct {
	mu       sync.Mutex
	next     int
	handlers map[events.SubscriptionID]busHandler
}

func (b *syncBus) Publish(event events.Event) error {
	for _, h := range b.handlers {
		if h.eventType == event.Type {
			_ = h.handle(event)
		}
	}
	return nil
}

func (b *syncBus) Subscribe(eventType string, handler events.EventHandler) (events.SubscriptionID, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	id := events.SubscriptionID(string(rune('a' + b.next)))
	b.handlers[id] = busHandler{eventType: eventType, handle: handler}
	return id, nil
}

func (b *syncBus) Unsubscribe(id events.SubscriptionID) error { delete(b.handlers, id); return nil }
func (b *syncBus) HasSubscribers(string) bool                 { return len(b.handlers) > 0 }
func (b *syncBus) Close() error                               { return nil }

func endOf(schemaID string, depth int) events.Event {
	return events.Event{Type: events.EventWorkflowEnded, Source: "run-of-" + schemaID, Data: map[string]any{
		"schemaId": schemaID, "status": "finished", "output": map[string]any{"total": 3}, "nodeId": "", "error": "",
		"metadata": map[string]any{"client": "acme"}, eventDepth: depth,
	}}
}

func TestEventRouter_StartsOnlyForTheEventsItWaitsFor(t *testing.T) {
	tests := []struct {
		name string
		cfg  internalworkflow.EventConfig
		from string
		want bool
	}{
		{name: "named workflow", cfg: internalworkflow.EventConfig{Workflows: []string{"other", "import"}}, from: "import", want: true},
		{name: "workflow that is not named", cfg: internalworkflow.EventConfig{Workflows: []string{"other"}}, from: "import"},
		{name: "any workflow", from: "import", want: true},
		{name: "itself", from: "orders"},
		{name: "itself, by name", cfg: internalworkflow.EventConfig{Workflows: []string{"orders"}}, from: "orders"},
		{name: "filter that matches", cfg: internalworkflow.EventConfig{Workflows: []string{"import"}, Filter: "output.total > 2"}, from: "import", want: true},
		{name: "filter that does not match", cfg: internalworkflow.EventConfig{Workflows: []string{"import"}, Filter: "output.total > 5"}, from: "import"},
		{name: "filter that fails", cfg: internalworkflow.EventConfig{Filter: "output.total > 2"}, from: "import"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.EventType = events.EventWorkflowEnded
			tt.cfg.Environment = "production"
			_, _, accepted, bus := newTestRouter(t, onEvent(tt.cfg))

			require.NoError(t, bus.Publish(endOf(tt.from, 1)))

			if !tt.want {
				assert.Empty(t, accepted.runs)
				return
			}
			require.Len(t, accepted.runs, 1)
			assert.Equal(t, "orders", accepted.runs[0].schemaID)
			assert.Equal(t, "production", accepted.runs[0].environment)
			assert.Equal(t, tt.from, accepted.runs[0].input["schemaId"])
		})
	}
}

func TestEventRouter_OnlyANamedWorkflowGivesWhatItsRunDid(t *testing.T) {
	_, _, named, namedBus := newTestRouter(t, onEvent(internalworkflow.EventConfig{EventType: events.EventWorkflowEnded, Workflows: []string{"import"}}))
	_, _, anyone, anyoneBus := newTestRouter(t, onEvent(internalworkflow.EventConfig{EventType: events.EventWorkflowEnded}))

	event := endOf("import", 1)
	require.NoError(t, namedBus.Publish(event))
	require.NoError(t, anyoneBus.Publish(event))

	assert.Equal(t, map[string]any{"total": 3}, named.runs[0].input["output"])
	for _, field := range eventDetails {
		assert.Contains(t, named.runs[0].input, field)
		assert.NotContains(t, anyone.runs[0].input, field)
	}
	assert.Contains(t, event.Data, "output", "the event of the other subscribers stays whole")
}

func TestEventRouter_StartsOnceForEachEndAndStopsACircle(t *testing.T) {
	_, _, accepted, bus := newTestRouter(t, onEvent(internalworkflow.EventConfig{EventType: events.EventWorkflowEnded}))

	require.NoError(t, bus.Publish(endOf("import", 1)))
	require.NoError(t, bus.Publish(endOf("import", 1)))
	assert.Len(t, accepted.runs, 1, "the same end counts once")

	require.NoError(t, bus.Publish(endOf("last", maxEventDepth)))
	require.NoError(t, bus.Publish(endOf("circle", maxEventDepth+1)))
	assert.Len(t, accepted.runs, 2, "the one after the limit starts nothing")
}

func TestEventRouterSync_FollowsTheSavedSchemas(t *testing.T) {
	r, graphs, accepted, bus := newTestRouter(t, &internalworkflow.TriggerConfig{Type: internalworkflow.TriggerHTTP})
	assert.Empty(t, bus.handlers)

	// The trigger is saved while the engine runs
	*graphs = *savedTrigger(t, onEvent(internalworkflow.EventConfig{EventType: events.EventWorkflowEnded}))
	require.NoError(t, r.sync())
	require.NoError(t, r.sync())
	require.Len(t, bus.handlers, 1)
	require.NoError(t, bus.Publish(endOf("import", 1)))
	assert.Len(t, accepted.runs, 1)

	// It waits for another event now
	*graphs = *savedTrigger(t, onEvent(internalworkflow.EventConfig{EventType: events.EventWorkflowFailed}))
	require.NoError(t, bus.Publish(endOf("before-the-sync", 1)))
	require.NoError(t, r.sync())
	require.NoError(t, bus.Publish(endOf("after-the-sync", 1)))
	assert.Len(t, accepted.runs, 1)
	assert.Equal(t, events.EventWorkflowFailed, r.routes["orders"].eventType)

	// A read that fails keeps the subscription, a schema that is gone does not
	graphs.err = errors.New("storage timeout")
	require.NoError(t, r.sync())
	assert.Len(t, bus.handlers, 1)
	graphs.err = repositories.ErrGraphNotFound
	require.NoError(t, r.sync())
	assert.Empty(t, bus.handlers)
}

func TestWorkflowHandler_End_TellsTheWorkflowsThatFollow(t *testing.T) {
	for _, failed := range []bool{true, false} {
		h, _, _ := startFailing(t, nil)
		bus := &syncBus{handlers: map[events.SubscriptionID]busHandler{}}
		h.eventBus = bus
		var got []events.Event
		for _, eventType := range []string{events.EventWorkflowFailed, events.EventWorkflowCompleted, events.EventWorkflowEnded} {
			_, err := bus.Subscribe(eventType, func(event events.Event) error { got = append(got, event); return nil })
			require.NoError(t, err)
		}

		want := events.EventWorkflowCompleted
		if failed {
			want = events.EventWorkflowFailed
			h.completeWithError("pay", "card refused")
		} else {
			h.workflow.SetState(internalworkflow.StateFinished)
			h.sendWorkflowCompleted()
		}

		require.Len(t, got, 2)
		assert.Equal(t, want, got[0].Type)
		assert.Equal(t, events.EventWorkflowEnded, got[1].Type)
		data := got[1].Data
		assert.Equal(t, "failing", data["schemaId"])
		assert.Equal(t, "Failing", data["workflowName"])
		assert.Equal(t, 1, data[eventDepth])
		if failed {
			assert.Equal(t, "pay", data["nodeId"])
			assert.Equal(t, "card refused", data["error"])
			assert.Nil(t, data["output"])
		} else {
			assert.Empty(t, data["error"])
		}
	}
}

func TestStartedDepth_CountsOnlyRunsThatAnEventStarted(t *testing.T) {
	tests := []struct {
		name    string
		trigger *internalworkflow.TriggerConfig
		depth   any
		want    int
	}{
		{name: "event", trigger: onEvent(internalworkflow.EventConfig{EventType: events.EventWorkflowEnded}), depth: 4, want: 4},
		{name: "event read from the database", trigger: onEvent(internalworkflow.EventConfig{EventType: events.EventWorkflowEnded}), depth: float64(4), want: 4},
		{name: "started by hand", trigger: onEvent(internalworkflow.EventConfig{EventType: events.EventWorkflowEnded}), want: 0},
		{name: "another trigger", trigger: &internalworkflow.TriggerConfig{Type: internalworkflow.TriggerHTTP}, depth: 4, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			graph, err := savedTrigger(t, tt.trigger).FindByID("orders")
			require.NoError(t, err)
			wf := internalworkflow.New(workflow.NewID(), graph, "default")
			input := map[string]any{}
			if tt.depth != nil {
				input[eventDepth] = tt.depth
			}
			wf.SetTriggerInput(input)
			wf.Trigger()

			assert.Equal(t, tt.want, startedDepth(wf))
		})
	}
}
