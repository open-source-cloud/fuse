package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func resumed(t *testing.T, wf *Workflow) *Workflow {
	t.Helper()
	again := restarted(t, wf, nil)
	again.Resume()
	return again
}

func TestStepKey_IsTheExecutionID(t *testing.T) {
	wf, execID := setupFailedWorkflow(t)

	assert.Equal(t, execID.String(), wf.StepKey(execID))
	assert.Equal(t, execID.String(), resumed(t, wf).StepKey(execID))
}

func TestStepKey_StaysWhenSomebodyRetriesTheStep(t *testing.T) {
	// Arrange
	wf, failed := setupFailedWorkflow(t)
	retry := func() workflow.ExecID {
		action, err := wf.RetryNode(failed)
		require.NoError(t, err)
		return action.(*workflowactions.RunFunctionAction).FunctionExecID
	}

	// Act
	first := retry()
	result := workflow.NewFunctionResult(workflow.FunctionError, nil)
	wf.SetResultFor(first, &result)
	wf.SetState(StateError)
	key := wf.StepKey(first)
	failed = first
	second := retry()

	// Assert
	require.NotEqual(t, first, second)
	assert.Equal(t, key, wf.StepKey(second))
	assert.Equal(t, key, resumed(t, wf).StepKey(second))
}

func TestStepKey_OfALoopComesFromThePlaceInTheList(t *testing.T) {
	// Arrange
	wf := newLoopBodyWorkflow(t)
	loop := workflow.NewExecID(1)
	start := func(index int) *workflowactions.RunFunctionAction {
		action, _, err := wf.StartForEachIteration(loop, index, "loop", map[string]any{"item": index})
		require.NoError(t, err)
		return action
	}

	// Act: the loop starts over, as after a restart, so the same places get new execution ids.
	a, b := start(0), start(1)
	a2 := finish(t, wf, a, map[string]any{"ok": true})
	again := start(0)
	again2 := finish(t, wf, again, map[string]any{"ok": true})

	// Assert
	keys := map[string]struct{}{}
	for _, step := range []*workflowactions.RunFunctionAction{a, b, a2} {
		keys[wf.StepKey(step.FunctionExecID)] = struct{}{}
	}
	assert.Len(t, keys, 3, "each step of each iteration has its own")
	require.NotEqual(t, a.FunctionExecID, again.FunctionExecID)
	assert.Equal(t, wf.StepKey(a.FunctionExecID), wf.StepKey(again.FunctionExecID))
	assert.Equal(t, wf.StepKey(a2.FunctionExecID), wf.StepKey(again2.FunctionExecID))
	after := resumed(t, wf)
	for _, step := range []*workflowactions.RunFunctionAction{a, b, a2, again, again2} {
		assert.Equal(t, wf.StepKey(step.FunctionExecID), after.StepKey(step.FunctionExecID))
	}
}
