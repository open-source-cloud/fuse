package actors

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unreadableGraphs lists the schemas but fails to read them while err is set.
type unreadableGraphs struct {
	services.GraphService
	err error
}

func (g *unreadableGraphs) FindByID(id string) (*internalworkflow.Graph, error) {
	if g.err != nil {
		return nil, g.err
	}
	return g.GraphService.FindByID(id)
}

func savedTrigger(t *testing.T, trigger *internalworkflow.TriggerConfig) *unreadableGraphs {
	t.Helper()
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: "orders", Name: "Orders",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "end", Function: "fuse/pkg/debug/nil"},
		},
		Edges:         []*internalworkflow.EdgeSchema{{ID: "e1", From: "start", To: "end"}},
		TriggerConfig: trigger,
	})
	require.NoError(t, err)
	repo := repositories.NewMemoryGraphRepository()
	require.NoError(t, repo.Save(graph))
	return &unreadableGraphs{GraphService: services.NewGraphService(repo, nil)}
}

func TestQueueManagerSync_KeepsConsumingAfterAFailedRead(t *testing.T) {
	// Arrange
	graphs := savedTrigger(t, &internalworkflow.TriggerConfig{
		Type: internalworkflow.TriggerQueue, Queue: &internalworkflow.QueueConfig{Driver: queue.DriverSQS, Queue: "q"},
	})
	m := newQueueManager(queueManagerDeps{graphService: graphs, defaultEnv: "default"})
	var warnings []string
	m.logf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	started := make([]*fakeConsumer, 0)
	m.newConsumer = func(_ context.Context, cfg queue.Config) (queue.Consumer, error) {
		started = append(started, &fakeConsumer{cfg: cfg, closed: make(chan struct{})})
		return started[len(started)-1], nil
	}
	require.NoError(t, m.sync())
	require.Len(t, started, 1)

	// Act: two reads in a row fail, then they work again
	graphs.err = errors.New("storage timeout")
	require.NoError(t, m.sync())
	require.NoError(t, m.sync())
	graphs.err = nil
	require.NoError(t, m.sync())

	// Assert
	assert.Len(t, started, 1, "the first consumer never stopped")
	assert.Equal(t, 1, m.size())
	require.Len(t, warnings, 1, "one warning for the whole failure")
	assert.Contains(t, warnings[0], "orders")

	// A schema that is gone stops its consumer
	graphs.err = repositories.ErrGraphNotFound
	require.NoError(t, m.sync())
	<-started[0].closed
	assert.Zero(t, m.size())
}

func TestEmailRouterReload_KeepsRoutesAfterAFailedRead(t *testing.T) {
	graphs := savedTrigger(t, &internalworkflow.TriggerConfig{
		Type: internalworkflow.TriggerEmail, Email: &internalworkflow.EmailConfig{Address: "orders@in.example.com"},
	})
	r := newEmailRouter(graphs, files.New(objectstore.NewMemoryObjectStore()), idempotency.NewMemoryStore(t.Context()), time.Hour)
	require.NoError(t, r.reload())
	require.Len(t, r.match("orders@in.example.com"), 1)

	graphs.err = errors.New("storage timeout")
	require.NoError(t, r.reload())

	assert.Len(t, r.match("orders@in.example.com"), 1)
}
