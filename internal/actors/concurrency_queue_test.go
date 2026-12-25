package actors

import (
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type queueProcess struct {
	subwfProcess
	scheduled []any
}

func (p *queueProcess) PID() gen.PID { return gen.PID{} }

func (p *queueProcess) SendAfter(_ any, message any, _ time.Duration) (gen.CancelFunc, error) {
	p.scheduled = append(p.scheduled, message)
	return func() bool { return true }, nil
}

func newQueue(t *testing.T, limit *workflow.ConcurrencyConfig) (*ConcurrencyQueue, *queueProcess, repositories.SlotRepository) {
	t.Helper()
	schema := &internalworkflow.GraphSchema{
		ID: "orders", Name: "orders", Concurrency: limit,
		Nodes: []*internalworkflow.NodeSchema{{ID: "n1", Function: "debug/nil"}, {ID: "n2", Function: "debug/nil"}},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "n1", To: "n2"}},
	}
	graph, err := internalworkflow.NewGraph(schema)
	require.NoError(t, err)
	graphs := repositories.NewMemoryGraphRepository()
	require.NoError(t, graphs.Save(graph))
	cfg := &config.Config{}
	process := &queueProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	queue := &ConcurrencyQueue{
		config:    cfg,
		slots:     repositories.NewMemorySlotRepository(),
		debounces: repositories.NewMemoryDebounceRepository(),
		graphs:    graphs,
		tracker:   activity.NewTracker(cfg),
	}
	queue.Process = process
	return queue, process, queue.slots
}

func enqueue(t *testing.T, slots repositories.SlotRepository, ids ...string) {
	t.Helper()
	for _, id := range ids {
		_, err := slots.Acquire(repositories.SlotRequest{WorkflowID: id, SchemaID: "orders", Limit: 1})
		require.NoError(t, err)
	}
}

func TestConcurrencyQueue_StartsTheNextWhenASlotIsFree(t *testing.T) {
	queue, process, slots := newQueue(t, &workflow.ConcurrencyConfig{Limit: 1})
	enqueue(t, slots, "1", "2", "3")

	require.NoError(t, queue.HandleMessage(gen.PID{}, concurrencyQueueNowMsg{}))
	assert.Empty(t, process.sent)

	require.NoError(t, slots.Release("1"))
	require.NoError(t, queue.HandleMessage(gen.PID{}, concurrencyQueueNowMsg{}))
	require.Len(t, process.sent, 1)
	assert.Equal(t, gen.Atom(actornames.WorkflowSupervisorName), process.sent[0].to)
	assert.Equal(t, admittedWorkflow{schemaID: "orders", workflowID: "2"}, process.sent[0].message)
}

func TestConcurrencyQueue_UsesTheCurrentLimitOfTheSchema(t *testing.T) {
	queue, process, slots := newQueue(t, nil)
	enqueue(t, slots, "1", "2", "3")

	require.NoError(t, queue.HandleMessage(gen.PID{}, concurrencyQueueNowMsg{}))

	assert.Len(t, process.sent, 2, "the limit was removed, so all start")
}

func TestConcurrencyQueue_TickOnlyReadsTheDatabaseWithWork(t *testing.T) {
	queue, process, slots := newQueue(t, &workflow.ConcurrencyConfig{Limit: 1})
	require.NoError(t, queue.Init())
	assert.True(t, queue.due(queue.waiting), "an earlier run may have left workflows")

	require.NoError(t, queue.HandleMessage(gen.PID{}, concurrencyQueueTickMsg{}))
	assert.False(t, queue.due(queue.waiting), "nothing waits")
	assert.Len(t, process.scheduled, 2, "it keeps ticking")

	enqueue(t, slots, "1", "2")
	require.NoError(t, queue.HandleMessage(gen.PID{}, concurrencyQueueNowMsg{}))
	assert.True(t, queue.due(queue.waiting))
}

func TestConcurrencyQueue_StartsWorkflowsWhoseDebounceIsOver(t *testing.T) {
	queue, process, _ := newQueue(t, nil)
	require.NoError(t, queue.HandleMessage(gen.PID{}, concurrencyQueueTickMsg{}))
	require.False(t, queue.debouncing)
	for id, wait := range map[string]time.Duration{"now": 0, "later": time.Hour} {
		_, _, err := queue.debounces.Join("node", repositories.DebounceRequest{
			WorkflowID: id, SchemaID: "orders", Key: id, Wait: wait, MaxWait: wait,
		})
		require.NoError(t, err)
	}

	require.NoError(t, queue.HandleMessage(gen.PID{}, debounceWaitsMsg{}))
	require.NoError(t, queue.HandleMessage(gen.PID{}, concurrencyQueueTickMsg{}))

	require.Len(t, process.sent, 1)
	assert.Equal(t, admittedWorkflow{schemaID: "orders", workflowID: "now"}, process.sent[0].message)
	assert.True(t, queue.debouncing, "one is still open")
	_, err := queue.debounces.Leave("node", "later")
	require.NoError(t, err)
	require.NoError(t, queue.HandleMessage(gen.PID{}, concurrencyQueueTickMsg{}))
	assert.False(t, queue.debouncing, "it stops reading the database")
}
