package workflow_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func asyncGraph(t *testing.T, resumable bool) *workflow.Graph {
	t.Helper()
	g, err := workflow.NewGraph(&workflow.GraphSchema{
		ID: "async", Name: "async",
		Nodes: []*workflow.NodeSchema{
			{ID: "start", Function: "fuse/pkg/debug/nil"},
			{ID: "slow", Function: "fuse/pkg/ai/agent"},
			{ID: "after", Function: "fuse/pkg/debug/nil"},
		},
		Edges: []*workflow.EdgeSchema{
			{ID: "e1", From: "start", To: "slow"},
			{ID: "e2", From: "slow", To: "after"},
		},
	})
	require.NoError(t, err)
	require.NoError(t, g.UpdateNodeMetadata("slow", &packages.FunctionMetadata{Resumable: resumable}))
	return g
}

// runToSlow starts a workflow whose second step said that its result comes later.
func runToSlow(t *testing.T, resumable bool) (*workflow.Workflow, *workflowactions.RunFunctionAction) {
	t.Helper()
	success, accepted := pkgwf.NewFunctionResultSuccess(), pkgwf.NewFunctionResultAsync()
	wf := workflow.New(pkgwf.NewID(), asyncGraph(t, resumable), "")
	start := wf.Trigger().(*workflowactions.RunFunctionAction)
	wf.SetResultFor(start.FunctionExecID, &success)
	slow := wf.Next(start.ThreadID).(*workflowactions.RunFunctionAction)
	wf.SetResultFor(slow.FunctionExecID, &accepted)
	return wf, slow
}

func restart(t *testing.T, wf *workflow.Workflow, resumable bool) (*workflow.Workflow, workflowactions.Action) {
	t.Helper()
	resumed := workflow.New(wf.ID(), asyncGraph(t, resumable), "")
	resumed.Journal().LoadFrom(wf.Journal().Entries())
	return resumed, resumed.Resume()
}

func TestResume_RunsACutOffStepAgainWithTheSameExecID(t *testing.T) {
	// Arrange
	wf, slow := runToSlow(t, true)

	// Act
	resumed, first := restart(t, wf, true)
	_, second := restart(t, resumed, true)

	// Assert
	for _, action := range []workflowactions.Action{first, second} {
		run, ok := action.(*workflowactions.RunFunctionAction)
		require.True(t, ok, "got %T", action)
		assert.Equal(t, slow.FunctionExecID, run.FunctionExecID)
		assert.Equal(t, slow.FunctionID, run.FunctionID)
	}
}

func TestResume_LeavesAStepThatWaitsForSomebodyOutside(t *testing.T) {
	// Arrange
	wf, slow := runToSlow(t, false)

	// Act
	resumed, action := restart(t, wf, false)

	// Assert
	assert.Equal(t, workflowactions.ActionNoop, action.Type())
	assert.True(t, resumed.IsCurrentExec(slow.FunctionExecID))
}

func TestResume_DoesNotRepeatAnAsyncStepThatDeliveredNothing(t *testing.T) {
	// Arrange: the step's real result is empty, so it looks like the first answer.
	wf, slow := runToSlow(t, true)
	done := pkgwf.FunctionResult{Async: true, Output: pkgwf.NewFunctionSuccessOutput(nil)}
	wf.SetResultFor(slow.FunctionExecID, &done)
	after := wf.Next(slow.ThreadID).(*workflowactions.RunFunctionAction)

	// Act
	_, action := restart(t, wf, true)

	// Assert
	run, ok := action.(*workflowactions.RunFunctionAction)
	require.True(t, ok, "got %T", action)
	assert.Equal(t, after.FunctionExecID, run.FunctionExecID)
}

func TestResume_DoesNotGrowTheJournal(t *testing.T) {
	// Arrange
	wf, _ := runToSlow(t, true)

	// Act
	resumed, _ := restart(t, wf, true)

	// Assert
	assert.Empty(t, resumed.Journal().NewEntries())
}
