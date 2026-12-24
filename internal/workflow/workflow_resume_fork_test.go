package workflow_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// One branch of a fork finished and the other waits for an async result when the engine
// restarts: resuming must not start the branches again.
func TestResume_DoesNotRestartBranchesWhileOneWaits(t *testing.T) {
	// Arrange
	graph := func() *workflow.Graph {
		g, err := workflow.NewGraph(&workflow.GraphSchema{
			ID: "fork", Name: "fork",
			Nodes: []*workflow.NodeSchema{
				{ID: "start", Function: "fuse/pkg/debug/nil"},
				{ID: "waits", Function: "fuse/pkg/debug/nil"},
				{ID: "ends", Function: "fuse/pkg/debug/nil"},
			},
			Edges: []*workflow.EdgeSchema{
				{ID: "e1", From: "start", To: "waits"},
				{ID: "e2", From: "start", To: "ends"},
			},
		})
		require.NoError(t, err)
		return g
	}
	success := pkgwf.NewFunctionResultSuccess()
	async := pkgwf.NewFunctionResultAsync()
	wf := workflow.New(pkgwf.NewID(), graph(), "")
	start := wf.Trigger().(*workflowactions.RunFunctionAction)
	wf.SetResultFor(start.FunctionExecID, &success)
	branches := wf.Next(start.ThreadID).(*workflowactions.RunParallelFunctionsAction).Actions
	require.Len(t, branches, 2)
	wf.SetResultFor(branches[0].FunctionExecID, &async)
	wf.SetResultFor(branches[1].FunctionExecID, &success)
	wf.Next(branches[1].ThreadID)

	// Act
	resumed := workflow.New(wf.ID(), graph(), "")
	resumed.Journal().LoadFrom(wf.Journal().Entries())
	action := resumed.Resume()

	// Assert
	assert.Equal(t, workflowactions.ActionNoop, action.Type())
	assert.True(t, resumed.IsCurrentExec(branches[0].FunctionExecID))
	assert.False(t, resumed.IsCurrentExec(branches[1].FunctionExecID))
	assert.False(t, resumed.IsCurrentExec("not-an-exec"))
}
