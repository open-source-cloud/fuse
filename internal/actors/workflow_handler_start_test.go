package actors

import (
	"errors"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type startProcess struct{ subwfProcess }

func (*startProcess) PID() gen.PID { return gen.PID{} }

// The supervisor waits for Init, so Init only asks for the start and touches no repository, which
// are nil here.
func TestWorkflowHandler_Init_LeavesTheStartToTheFirstMessage(t *testing.T) {
	args := WorkflowHandlerInitArgs{schemaID: "schema", workflowID: workflow.NewID()}
	process := &startProcess{subwfProcess{log: &subwfLog{}}}
	handler := &WorkflowHandler{accepted: services.NewAcceptedWorkflows(), tracker: activity.NewTracker(&config.Config{})}
	handler.Process = process

	require.NoError(t, handler.Init(args))

	require.Len(t, process.sent, 1)
	assert.Equal(t, startWorkflowMsg{args: args}, process.sent[0].message)
	assert.True(t, handler.tracked)
}

func TestWorkflowHandler_Start_StopsTheInstanceWhenTheSchemaIsMissing(t *testing.T) {
	id := workflow.NewID()
	process := &subwfProcess{log: &subwfLog{}}
	handler := &WorkflowHandler{
		accepted:           services.NewAcceptedWorkflows(),
		tracker:            activity.NewTracker(&config.Config{}),
		config:             &config.Config{},
		workflowRepository: repositories.NewMemoryWorkflowRepository(),
		graphService:       services.NewGraphService(repositories.NewMemoryGraphRepository(), nil),
		startSlots:         make(chan struct{}, 1),
	}
	handler.Process = process

	err := handler.HandleMessage(gen.PID{}, startWorkflowMsg{args: WorkflowHandlerInitArgs{schemaID: "gone", workflowID: id}})

	require.NoError(t, err)
	require.Len(t, process.sent, 1)
	assert.Equal(t, messaging.NewWorkflowCompletedMessage(id, "start-failed"), process.sent[0].message)
	assert.Empty(t, handler.startSlots, "the slot must be free again")

	// A message that was already waiting finds no workflow and is dropped.
	assert.NoError(t, handler.HandleMessage(gen.PID{}, messaging.NewCancelWorkflowMessage(id, "test")))
}

// Nothing else remembers a cron, event or sub-workflow trigger that could not be saved.
func TestWorkflowHandler_Start_TriesToSaveAgain(t *testing.T) {
	process := &retryProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	graphs := services.NewGraphService(repositories.NewMemoryGraphRepository(), packages.NewPackageRegistry())
	schema := mocks.SmallTestGraphSchema()
	graph, err := internalworkflow.NewGraph(schema)
	require.NoError(t, err)
	handler := &WorkflowHandler{
		accepted:           services.NewAcceptedWorkflows(),
		tracker:            activity.NewTracker(&config.Config{}),
		config:             &config.Config{},
		workflowRepository: brokenWorkflows{repositories.NewMemoryWorkflowRepository()},
		graphService:       oneGraph{GraphService: graphs, graph: graph},
		startSlots:         make(chan struct{}, 1),
	}
	handler.Process = process
	msg := startWorkflowMsg{args: WorkflowHandlerInitArgs{schemaID: schema.ID, workflowID: workflow.NewID()}}

	require.NoError(t, handler.HandleMessage(gen.PID{}, msg))

	msg.failedSaves = 1
	assert.Equal(t, []any{msg}, process.later)
	assert.Empty(t, process.sent, "the instance stays")

	msg.failedSaves = maxSaveAttempts - 1
	require.NoError(t, handler.HandleMessage(gen.PID{}, msg))
	assert.Len(t, process.later, 1)
	require.Len(t, process.sent, 1)
	assert.Equal(t, messaging.NewWorkflowCompletedMessage(msg.args.workflowID, "start-failed"), process.sent[0].message)
}

type brokenWorkflows struct {
	repositories.WorkflowRepository
}

func (brokenWorkflows) Create(*internalworkflow.Workflow) error { return errors.New("no database") }

type oneGraph struct {
	services.GraphService
	graph *internalworkflow.Graph
}

func (g oneGraph) FindByID(string) (*internalworkflow.Graph, error) { return g.graph, nil }
