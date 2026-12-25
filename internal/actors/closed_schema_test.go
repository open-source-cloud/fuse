package actors

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages/functions/email"
	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// anyGraphs has every schema, except the deleted ones. Those in off are turned off.
type anyGraphs struct {
	services.GraphService
	off, deleted map[string]bool
}

func newAnyGraphs() *anyGraphs {
	return &anyGraphs{off: map[string]bool{}, deleted: map[string]bool{}}
}

func (g *anyGraphs) FindByID(id string) (*internalworkflow.Graph, error) {
	if g.deleted[id] {
		return nil, repositories.ErrGraphNotFound
	}
	schema := mocks.SmallTestGraphSchema()
	schema.ID = id
	graph, err := internalworkflow.NewGraph(schema)
	if err == nil && g.off[id] {
		graph.SetDisabled(&internalworkflow.Disabled{At: time.Now()})
	}
	return graph, err
}

// closeSchema turns a schema off or deletes it, as another replica does.
var closeSchema = map[string]func(g *anyGraphs, id string){
	"turned off": func(g *anyGraphs, id string) { g.off[id] = true },
	"deleted":    func(g *anyGraphs, id string) { g.deleted[id] = true },
}

func TestQueueManagerHandler_ClosedSchemaLeavesTheMessage(t *testing.T) {
	for name, closeIt := range closeSchema {
		t.Run(name, func(t *testing.T) {
			m, _, sent := newTestQueueManager(t, true)
			graphs := newAnyGraphs()
			m.graphService = graphs
			stopped := false
			m.running[testQueueRoute.schemaID] = &runningConsumer{signature: testQueueRoute.signature(), cancel: func() { stopped = true }}
			closeIt(graphs, testQueueRoute.schemaID)

			err := m.handler(testQueueRoute, "default")(context.Background(), queue.Message{ID: "m1", Body: []byte("x")})

			require.Error(t, err, "an error gives the message back to the queue")
			assert.Empty(t, sent.all())
			assert.True(t, stopped, "the consumer must not take the message again and again")
			assert.Empty(t, m.running)
		})
	}
}

func TestEmailRouter_ClosedSchemaTakesNoMail(t *testing.T) {
	for name, closeIt := range closeSchema {
		t.Run(name, func(t *testing.T) {
			r, sent := newTestEmailRouter(t, emailRoute{schemaID: "orders", address: "orders@in.example.com"})
			graphs := newAnyGraphs()
			r.schemas.graphs = graphs
			require.True(t, r.Accepts("orders@in.example.com"))

			closeIt(graphs, "orders")

			assert.False(t, r.Accepts("orders@in.example.com"))
			require.NoError(t, r.Deliver(context.Background(), email.Inbound{
				From: "ana@example.com", To: []string{"orders@in.example.com"}, Raw: []byte(routerTestMsg),
			}))
			assert.Empty(t, *sent)
		})
	}
}

func TestWorkflowHandler_SubWorkflow_ClosedChildFailsTheStep(t *testing.T) {
	for name, closeIt := range closeSchema {
		t.Run(name, func(t *testing.T) {
			// Arrange: a run crashed after it parked on a child that was never saved
			workflowRepo := repositories.NewMemoryWorkflowRepository()
			journalRepo := repositories.NewMemoryJournalRepository()
			parent, action, childID := parkOnSubWorkflow(t, workflowRepo, journalRepo)
			graphs := newAnyGraphs()
			closeIt(graphs, subwfChildSchemaID)

			// Act
			resumed, process := resumeParentOn(t, parent, workflowRepo, journalRepo, graphs)

			// Assert
			assert.Zero(t, countChildTriggers(process))
			entry, _ := resumed.AuditLog().Get(action.FunctionExecID.String())
			require.NotNil(t, entry.Result)
			assert.Equal(t, workflow.FunctionError, entry.Result.Output.Status)
			assert.Equal(t, childID.String(), entry.Result.Output.Data["workflowId"])
			assert.Contains(t, entry.Result.Output.Data["error"], subwfChildSchemaID)
		})
	}
}

// Every replica holds the schedule in memory, and none of them is told about the change.
func TestCronEngine_ClosedSchemaStartsNothingOnAnyReplica(t *testing.T) {
	for name, closeIt := range map[string]func(repositories.GraphRepository) error{
		"turned off": func(g repositories.GraphRepository) error {
			return g.Disable(cronSchema, internalworkflow.Disabled{At: time.Now()})
		},
		"deleted": func(g repositories.GraphRepository) error { return g.Delete(cronSchema, time.Now()) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCronCluster(t, 2, dailyCron(nil))
			require.NoError(t, closeIt(c.graphs.repo))
			c.clock = cronTime("2026-12-20T06:00:00Z")
			for _, e := range c.engines {
				e.lastSync = c.clock // the change is newer than what they read
				e.step(false)
			}

			assert.Empty(t, c.dates())
			assert.Empty(t, c.runs(), "the time is not used up")
		})
	}
}

func TestCronEngine_TurnedOnAgainGoesOnFromNow(t *testing.T) {
	c := newCronCluster(t, 2, dailyCron(func(cfg *internalworkflow.CronConfig) { cfg.CatchUp = internalworkflow.CatchUpAll }))
	require.NoError(t, c.graphs.repo.Disable(cronSchema, internalworkflow.Disabled{At: c.now()}))
	c.goTo("2026-12-22T12:00:00Z")
	require.Empty(t, c.dates())

	state, err := c.schedules.Get(cronSchema)
	require.NoError(t, err)
	schemaSwitch := services.NewSchemaSwitch(c.graphs.repo, c.schedules)
	_, err = schemaSwitch.Enable(cronSchema)
	require.NoError(t, err)
	moved, err := c.schedules.Get(cronSchema)
	require.NoError(t, err)
	assert.True(t, moved.Cursor.After(state.Cursor))
}

func TestCronEngine_ClosedSchemaKeepsItsWaitingRunsFromStarting(t *testing.T) {
	c := newCronCluster(t, 2, dailyCron(func(cfg *internalworkflow.CronConfig) { cfg.Overlap = internalworkflow.OverlapWait }))
	c.goTo("2026-12-20T06:00:00Z")
	c.finish(0, internalworkflow.StateRunning)
	c.goTo("2026-12-21T06:00:00Z")
	require.Equal(t, []schedule.RunStatus{"started", "waiting"}, c.runs())

	require.NoError(t, c.graphs.repo.Disable(cronSchema, internalworkflow.Disabled{At: c.now()}))
	c.finish(0, internalworkflow.StateFinished)
	c.step()
	c.step()

	assert.Equal(t, []string{"2026-12-20"}, c.dates())
}

func TestConcurrencyQueue_StartsWaitingRunsOfADeletedSchema(t *testing.T) {
	queue, process, slots := newQueue(t, &workflow.ConcurrencyConfig{Limit: 1})
	graph, err := queue.graphs.FindByID("orders")
	require.NoError(t, err)
	schema := graph.Schema()
	require.NoError(t, queue.graphs.SaveVersion(&internalworkflow.SchemaVersion{SchemaID: "orders", Version: 1, Schema: schema, IsActive: true}))
	enqueue(t, slots, "wf-1", "wf-2")
	require.NoError(t, slots.Release("wf-1"))
	require.NoError(t, queue.graphs.Delete("orders", time.Now()))

	queue.round()

	assert.Len(t, process.sent, 1)
}
