package workflow

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// restartLoop rebuilds the workflow from its journal, as a new process does.
func restartLoop(wf *Workflow) (*Workflow, workflowactions.Action) {
	resumed := New(wf.ID(), wf.Graph(), "default")
	resumed.Journal().LoadFrom(wf.Journal().Entries())
	return resumed, resumed.Resume()
}

func TestResume_StartsAnInterruptedLoopAgain(t *testing.T) {
	wf := newLoopBodyWorkflow(t)
	loop := finish(t, wf, currentStep(t, wf, 0), nil)
	first := startIteration(t, wf, "a")
	wf.SetResultFor(first.FunctionExecID, &workflow.FunctionResult{Output: workflow.NewFunctionSuccessOutput(map[string]any{"ok": false})})
	wf.Next(first.ThreadID)
	second := startIteration(t, wf, "b")

	// Act: one iteration is done and another is running when the engine restarts.
	resumed, action := restartLoop(wf)

	run, ok := action.(*workflowactions.RunFunctionAction)
	require.True(t, ok, "only the loop step runs again, not the iteration: %T", action)
	assert.Equal(t, loop.FunctionExecID, run.FunctionExecID)
	assert.False(t, resumed.IsCurrentExec(second.FunctionExecID), "results of the old iteration are ignored")
}

func TestResume_ContinuesAfterACompletedLoop(t *testing.T) {
	wf := newLoopBodyWorkflow(t)
	loop := finish(t, wf, currentStep(t, wf, 0), nil)
	for _, item := range []string{"a", "b", "c"} {
		step := startIteration(t, wf, item)
		wf.SetResultFor(step.FunctionExecID, &workflow.FunctionResult{Output: workflow.NewFunctionSuccessOutput(map[string]any{"ok": false})})
		wf.Next(step.ThreadID)
	}
	wf.CompleteForEach(loop.FunctionExecID, []any{"a", "b", "c"})
	done, ok := wf.Next(loop.ThreadID).(*workflowactions.RunFunctionAction)
	require.True(t, ok)

	// Act: the step after the loop is running, then it waits for an async result.
	_, running := restartLoop(wf)
	async := workflow.NewFunctionResultAsync()
	wf.SetResultFor(done.FunctionExecID, &async)
	resumed, waiting := restartLoop(wf)

	run, ok := running.(*workflowactions.RunFunctionAction)
	require.True(t, ok, "only the step after the loop runs again: %T", running)
	assert.Equal(t, done.FunctionExecID, run.FunctionExecID)
	assert.Equal(t, workflowactions.ActionNoop, waiting.Type())
	assert.True(t, resumed.IsCurrentExec(done.FunctionExecID), "the step keeps waiting for its result")
}

func currentStep(t *testing.T, wf *Workflow, threadID uint16) *workflowactions.RunFunctionAction {
	t.Helper()
	current := wf.threads.Get(threadID)
	require.NotNil(t, current)
	return &workflowactions.RunFunctionAction{ThreadID: threadID, FunctionExecID: current.CurrentExecID()}
}
