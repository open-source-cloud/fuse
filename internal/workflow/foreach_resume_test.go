package workflow

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/transport"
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
	loop := finish(t, wf, firstStep(t, wf), nil)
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

func TestAbandonedWorkerSteps_AreThoseOfTheInterruptedLoop(t *testing.T) {
	wf := newLoopBodyWorkflow(t)
	giveStepsToWorkers(wf)
	finish(t, wf, firstStep(t, wf), nil)
	first := startIteration(t, wf, "a")
	finished := workflow.FunctionResult{Output: workflow.NewFunctionSuccessOutput(map[string]any{"ok": false})}
	wf.SetResultFor(first.FunctionExecID, &finished)
	wf.Next(first.ThreadID)
	second := startIteration(t, wf, "b")
	accepted := workflow.NewFunctionResultAsync()
	wf.SetResultFor(second.FunctionExecID, &accepted)

	assert.Equal(t, []workflow.ExecID{second.FunctionExecID}, wf.AbandonedWorkerSteps())
}

func TestResume_ContinuesAfterACompletedLoop(t *testing.T) {
	wf := newLoopBodyWorkflow(t)
	loop := finish(t, wf, firstStep(t, wf), nil)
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

// firstStep returns the step that the first thread is on.
func firstStep(t *testing.T, wf *Workflow) *workflowactions.RunFunctionAction {
	t.Helper()
	current := wf.threads.Get(0)
	require.NotNil(t, current)
	return &workflowactions.RunFunctionAction{ThreadID: 0, FunctionExecID: current.CurrentExecID()}
}

func TestResume_AsksAgainForAStepThatWorkersTake(t *testing.T) {
	wf := newLoopBodyWorkflow(t)
	step := firstStep(t, wf)
	accepted := workflow.NewFunctionResultAsync()
	wf.SetResultFor(step.FunctionExecID, &accepted)

	_, waiting := restartLoop(wf)
	giveStepsToWorkers(wf)
	resumed, action := restartLoop(wf)

	assert.Equal(t, workflowactions.ActionNoop, waiting.Type())
	run, ok := action.(*workflowactions.RunFunctionAction)
	require.True(t, ok, "%T", action)
	assert.Equal(t, step.FunctionExecID, run.FunctionExecID)
	assert.True(t, resumed.IsWorkerStep(step.FunctionExecID))
	assert.Zero(t, resumed.FailedTries(step.FunctionExecID))

	resumed.SetResultFor(step.FunctionExecID, &workflow.FunctionResult{Output: workflow.NewFunctionOutput(workflow.FunctionError, nil)})
	assert.Equal(t, 1, resumed.FailedTries(step.FunctionExecID))
}

func giveStepsToWorkers(wf *Workflow) {
	for _, node := range wf.graph.nodes {
		metadata := packages.FunctionMetadata{}
		if node.functionMetadata != nil {
			metadata = *node.functionMetadata
		}
		metadata.Transport = transport.Pull
		node.functionMetadata = &metadata
	}
}
