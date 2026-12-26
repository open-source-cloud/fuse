package workflow

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// The mutation tests showed that these rules could change without a test that failed.

func TestFinishedIterations_AreKnownAfterARestart(t *testing.T) {
	// Arrange: the first item ended, the second is in its first step, and another loop ended its first item.
	wf := newLoopBodyWorkflow(t)
	loop, other := workflow.NewExecID(1), workflow.NewExecID(2)
	end := func(loop workflow.ExecID, index int, result map[string]any) {
		step, threadID, err := wf.StartForEachIteration(loop, index, "loop", map[string]any{"item": index})
		require.NoError(t, err)
		wf.SetResultFor(step.FunctionExecID, &workflow.FunctionResult{Output: workflow.NewFunctionSuccessOutput(result)})
		wf.Journal().Append(JournalEntry{Type: JournalForEachIterationCompleted, ThreadID: threadID, ExecID: loop.String()})
	}
	end(loop, 0, map[string]any{"ok": "first"})
	end(other, 0, map[string]any{"ok": "of the other loop"})
	_, _, err := wf.StartForEachIteration(loop, 1, "loop", map[string]any{"item": 1})
	require.NoError(t, err)

	// Act
	finished := resumed(t, wf).FinishedIterations(loop)

	// Assert
	assert.Equal(t, map[int]any{0: map[string]any{"ok": "first"}}, finished)
}

func TestForEachRestore_CountsEachItemOnce(t *testing.T) {
	loop := func() *ForEachState { return NewForEachState(workflow.NewExecID(0), 0, "loop", []any{"a", "b"}, 1, 1) }

	s := loop()
	assert.False(t, s.Restore(map[int]any{0: "done", 2: "not in the list", -1: "not in the list"}))
	assert.False(t, s.Restore(map[int]any{0: "done"}), "the same item again")
	assert.Equal(t, 1, s.Completed)
	assert.Equal(t, []int{1}, s.FirstBatches(), "goes on with the other item")

	assert.True(t, loop().Restore(map[int]any{0: "done", 1: "done"}))
}

func TestResume_RunsOnlyTheLoop_WhenAStepOfAnItemEndedAndStartedNothing(t *testing.T) {
	wf := newLoopBodyWorkflow(t)
	loop := finish(t, wf, firstStep(t, wf), nil)
	item := startIteration(t, wf, "a")
	wf.SetResultFor(item.FunctionExecID, &workflow.FunctionResult{Output: workflow.NewFunctionSuccessOutput(map[string]any{"ok": true})})

	_, action := restartLoop(wf)

	run, ok := action.(*workflowactions.RunFunctionAction)
	require.True(t, ok, "%T", action)
	assert.Equal(t, loop.FunctionExecID, run.FunctionExecID)
}

func TestThreads_ADynamicIDIsAboveTheGraphAndFree(t *testing.T) {
	const lastStatic = 7
	threads := newThreads()
	threads.New(3, workflow.NewExecID(3))

	first, ok := threads.AllocateDynamicID(lastStatic)
	require.True(t, ok)
	assert.Equal(t, uint16(lastStatic+1), first)

	threads.New(first, workflow.NewExecID(first))
	for range 3 * 4096 { // more iterations than there are IDs
		id, ok := threads.AllocateDynamicID(lastStatic)
		require.True(t, ok)
		require.Greater(t, id, first, "taken, or it belongs to a node that did not start yet")
		execID := workflow.NewExecID(id)
		require.Equal(t, id, execID.Thread(), "the exec ID names the thread")
		threads.New(id, execID)
		threads.Remove(id)
	}
}

func TestThreads_NoIDIsLeft(t *testing.T) {
	const lastStatic = 4095 - 2
	threads := newThreads()
	for range 2 {
		id, ok := threads.AllocateDynamicID(lastStatic)
		require.True(t, ok)
		threads.New(id, workflow.NewExecID(id))
	}

	_, ok := threads.AllocateDynamicID(lastStatic)

	assert.False(t, ok)
}

func TestHandleNodeFailure_WaitsLongerBeforeEachTry(t *testing.T) {
	graph, err := NewGraph(&GraphSchema{ID: "retries", Name: "retries", Edges: []*EdgeSchema{{ID: "e", From: "call", To: "end"}}, Nodes: []*NodeSchema{{
		ID: "call", Function: "fn/call", Retry: &RetryPolicy{MaxAttempts: 4, Backoff: BackoffConfig{
			Type: BackoffExponential, InitialInterval: FlexibleDuration(time.Second), MaxInterval: FlexibleDuration(5 * time.Second), Multiplier: 2,
		}},
	}, {ID: "end", Function: "fn/end"}}})
	require.NoError(t, err)
	wf := New(workflow.NewID(), graph, "default")
	step := wf.Trigger().(*workflowactions.RunFunctionAction)

	delays := make([]time.Duration, 0, 4)
	for range 4 {
		retry, ok := wf.HandleNodeFailure(step.ThreadID, step.FunctionExecID).(*workflowactions.RetryFunctionAction)
		require.True(t, ok)
		delays = append(delays, retry.Delay)
	}

	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second}, delays)
	assert.Nil(t, wf.HandleNodeFailure(step.ThreadID, step.FunctionExecID))
}

func TestResume_TriesAFailedStepAgain_WhenItWaitedForItsNextTry(t *testing.T) {
	graph, err := NewGraph(&GraphSchema{ID: "retries", Name: "retries", Edges: []*EdgeSchema{{ID: "e", From: "call", To: "end"}}, Nodes: []*NodeSchema{{
		ID: "call", Function: "fn/call", Retry: &RetryPolicy{MaxAttempts: 1, Backoff: BackoffConfig{Type: BackoffFixed, InitialInterval: FlexibleDuration(time.Hour)}},
	}, {ID: "end", Function: "fn/end"}}})
	require.NoError(t, err)
	wf := New(workflow.NewID(), graph, "default")
	step := wf.Trigger().(*workflowactions.RunFunctionAction)
	failure := &workflow.FunctionResult{Output: workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": "away"})}
	wf.SetResultFor(step.FunctionExecID, failure)
	require.NotNil(t, wf.HandleNodeFailure(step.ThreadID, step.FunctionExecID))

	after := New(wf.ID(), graph, "default")
	after.Journal().LoadFrom(wf.Journal().Entries())
	run, ok := after.Resume().(*workflowactions.RunFunctionAction)

	require.True(t, ok, "the step was forgotten")
	assert.Equal(t, step.FunctionExecID, run.FunctionExecID)
	after.SetResultFor(step.FunctionExecID, failure)
	assert.Nil(t, after.HandleNodeFailure(step.ThreadID, step.FunctionExecID), "the try before the restart counts")
}
