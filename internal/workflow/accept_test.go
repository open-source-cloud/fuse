package workflow_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
)

func TestWorkflow_Start(t *testing.T) {
	input := map[string]any{"orderId": "42"}
	graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	accepted := workflow.New("wf-1", graph, "")
	accepted.Accept(input)
	begun := workflow.New("wf-1", graph, "")
	begun.Accept(input)
	first, ok := begun.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)

	start := func(t *testing.T, entries []workflow.JournalEntry) (*workflow.Workflow, *workflowactions.RunFunctionAction) {
		t.Helper()
		wf := workflow.New("wf-1", graph, "")
		wf.Journal().LoadFrom(entries)
		action, isRun := wf.Start().(*workflowactions.RunFunctionAction)
		require.True(t, isRun)
		return wf, action
	}

	t.Run("an accepted workflow starts with its input", func(t *testing.T) {
		wf, action := start(t, accepted.Journal().Entries())
		assert.Equal(t, input, action.Args)
		assert.EqualValues(t, 3, wf.Journal().LastSequence())
	})
	t.Run("a workflow saved by an older version starts without input", func(t *testing.T) {
		_, action := start(t, nil)
		assert.Empty(t, action.Args)
	})
	t.Run("a first step that was already saved runs again instead of a second one", func(t *testing.T) {
		wf, action := start(t, begun.Journal().Entries())
		assert.Equal(t, first.FunctionExecID, action.FunctionExecID)
		assert.Equal(t, input, action.Args)
		assert.Empty(t, wf.Journal().NewEntries())
	})
}
