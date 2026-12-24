package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type startProcess struct{ subwfProcess }

func (*startProcess) PID() gen.PID { return gen.PID{} }

// The supervisor waits for Init, so Init only asks for the start and touches no repository, which
// are nil here.
func TestWorkflowHandler_Init_LeavesTheStartToTheFirstMessage(t *testing.T) {
	args := WorkflowHandlerInitArgs{schemaID: "schema", workflowID: workflow.NewID()}
	process := &startProcess{subwfProcess{log: &subwfLog{}}}
	handler := &WorkflowHandler{tracker: activity.NewTracker(&config.Config{})}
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
		config:             &config.Config{},
		workflowRepository: repositories.NewMemoryWorkflowRepository(),
		graphService:       services.NewGraphService(repositories.NewMemoryGraphRepository(), nil, nil),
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
