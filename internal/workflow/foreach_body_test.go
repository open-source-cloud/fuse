package workflow

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newLoopBodyWorkflow builds trigger → loop, whose body is
//
//	first → {ok: second, onError: recover} and second → last
//
// and starts the loop's thread, so iterations get IDs as in a run.
func newLoopBodyWorkflow(t *testing.T) *Workflow {
	t.Helper()
	flow := func(variable, to string) InputMapping {
		return InputMapping{Source: SourceFlow, Variable: variable, MapTo: to}
	}
	graph, err := NewGraph(&GraphSchema{
		ID: "loop-body", Name: "loop body",
		Nodes: []*NodeSchema{
			{ID: "trigger", Function: "fn/nil"}, {ID: "loop", Function: "system/foreach"},
			{ID: "first", Function: "fn/first"}, {ID: "second", Function: "fn/second"},
			{ID: "last", Function: "fn/last"}, {ID: "recover", Function: "fn/recover"},
			{ID: "done", Function: "fn/nil"},
		},
		Edges: []*EdgeSchema{
			{ID: "e1", From: "trigger", To: "loop"},
			{ID: "e2", From: "loop", To: "first", Conditional: &EdgeCondition{Name: "each", Value: "each"}},
			{ID: "e3", From: "loop", To: "done", Conditional: &EdgeCondition{Name: "done", Value: "done"}},
			{ID: "e4", From: "first", To: "second", Conditional: &EdgeCondition{Name: "ok", Value: true},
				Input: []InputMapping{flow("first.value", "value")}},
			{ID: "e5", From: "first", To: "recover", OnError: true,
				Input: []InputMapping{flow("first.error", "error"), flow("loop.item", "item")}},
			{ID: "e6", From: "second", To: "last",
				Input: []InputMapping{flow("first.value", "first"), flow("loop.item", "item")}},
		},
	})
	require.NoError(t, err)
	custom := packages.FunctionInputMetadata{CustomParameters: true}
	for _, id := range []string{"trigger", "second", "last", "recover", "done"} {
		require.NoError(t, graph.UpdateNodeMetadata(id, &packages.FunctionMetadata{Input: custom}))
	}
	require.NoError(t, graph.UpdateNodeMetadata("loop", &packages.FunctionMetadata{
		Output: packages.FunctionOutputMetadata{ConditionalOutput: true, ConditionalOutputField: "_foreach_phase"},
	}))
	require.NoError(t, graph.UpdateNodeMetadata("first", &packages.FunctionMetadata{
		Input:  custom,
		Output: packages.FunctionOutputMetadata{ConditionalOutput: true, ConditionalOutputField: "ok"},
	}))
	wf := New(workflow.NewID(), graph, "default")
	wf.Trigger()
	return wf
}

func startIteration(t *testing.T, wf *Workflow, item string) *workflowactions.RunFunctionAction {
	t.Helper()
	action, _, err := wf.StartForEachIteration("", 0, "loop", map[string]any{"item": item})
	require.NoError(t, err)
	return action
}

// finish records a result and returns the step that follows it on the same thread.
func finish(t *testing.T, wf *Workflow, step *workflowactions.RunFunctionAction, data map[string]any) *workflowactions.RunFunctionAction {
	t.Helper()
	wf.SetResultFor(step.FunctionExecID, &workflow.FunctionResult{Output: workflow.NewFunctionSuccessOutput(data)})
	next, ok := wf.Next(step.ThreadID).(*workflowactions.RunFunctionAction)
	require.True(t, ok, "the body goes on")
	return next
}

func TestForEachBody_IterationsRunEveryNodeOnTheirOwnThread(t *testing.T) {
	wf := newLoopBodyWorkflow(t)
	a, b := startIteration(t, wf, "a"), startIteration(t, wf, "b")

	// Act: both iterations go through the body at the same time.
	a2 := finish(t, wf, a, map[string]any{"ok": true, "value": "from a"})
	b2 := finish(t, wf, b, map[string]any{"ok": true, "value": "from b"})
	a3 := finish(t, wf, a2, nil)
	b3 := finish(t, wf, b2, nil)

	assert.Equal(t, a.ThreadID, a3.ThreadID)
	assert.Equal(t, b.ThreadID, b3.ThreadID)
	assert.Equal(t, a.ThreadID, a3.FunctionExecID.Thread(), "an async result finds its iteration by the exec ID")
	assert.Equal(t, map[string]any{"first": "from a", "item": "a"}, a3.Args, "not the values of the other iteration")
	assert.Equal(t, map[string]any{"first": "from b", "item": "b"}, b3.Args)

	wf.SetResultFor(a3.FunctionExecID, &workflow.FunctionResult{Output: workflow.NewFunctionSuccessOutput(map[string]any{"out": "a"})})
	assert.Equal(t, workflowactions.ActionNoop, wf.Next(a3.ThreadID).Type(), "the end of the body ends the iteration")
	assert.Equal(t, map[string]any{"out": "a"}, wf.LastResultForThread(a.ThreadID))
}

func TestForEachBody_ErrorEdgeStaysInTheIteration(t *testing.T) {
	wf := newLoopBodyWorkflow(t)
	a, b := startIteration(t, wf, "a"), startIteration(t, wf, "b")
	finish(t, wf, b, map[string]any{"ok": true, "value": "from b"})

	wf.SetResultFor(a.FunctionExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": "boom"}),
	})
	recovery, ok := wf.HandleNodeFailure(a.ThreadID, a.FunctionExecID).(*workflowactions.RunFunctionAction)

	require.True(t, ok)
	assert.Equal(t, "fn/recover", recovery.FunctionID)
	assert.Equal(t, a.ThreadID, recovery.ThreadID)
	assert.Equal(t, map[string]any{"error": "boom", "item": "a"}, recovery.Args)
}

// newForkingLoop builds trigger → loop, whose body is a → {b, c}. The two edges lead to targets.
func newForkingLoop(t *testing.T, targets [2]string) *Workflow {
	t.Helper()
	graph, err := NewGraph(&GraphSchema{
		ID: "fork", Name: "fork",
		Nodes: []*NodeSchema{
			{ID: "trigger", Function: "fn/nil"}, {ID: "loop", Function: "system/foreach"},
			{ID: "a", Function: "fn/a"}, {ID: "b", Function: "fn/b"}, {ID: "c", Function: "fn/c"},
		},
		Edges: []*EdgeSchema{
			{ID: "e1", From: "trigger", To: "loop"},
			{ID: "e2", From: "loop", To: "a", Conditional: &EdgeCondition{Name: "each", Value: "each"}},
			{ID: "e3", From: "a", To: targets[0]},
			{ID: "e4", From: "a", To: targets[1]},
		},
	})
	require.NoError(t, err)
	custom := packages.FunctionInputMetadata{CustomParameters: true}
	for _, id := range []string{"trigger", "loop", "a", "b", "c"} {
		require.NoError(t, graph.UpdateNodeMetadata(id, &packages.FunctionMetadata{Input: custom}))
	}
	wf := New(workflow.NewID(), graph, "default")
	wf.Trigger()
	return wf
}

func TestForEachBody_TwoBranchesFailTheWorkflow(t *testing.T) {
	wf := newForkingLoop(t, [2]string{"b", "c"})
	step := startIteration(t, wf, "a")
	wf.SetResultFor(step.FunctionExecID, &workflow.FunctionResult{Output: workflow.NewFunctionSuccessOutput(nil)})

	fail, ok := wf.Next(step.ThreadID).(*workflowactions.FailAction)

	require.True(t, ok)
	assert.Equal(t, "a", fail.NodeID)
	assert.Contains(t, fail.Reason, "system/subworkflow", "it says what to do")
}

func TestForEachBody_TwoEdgesToTheSameStepGoOn(t *testing.T) {
	wf := newForkingLoop(t, [2]string{"b", "b"})

	next := finish(t, wf, startIteration(t, wf, "a"), nil)

	assert.Equal(t, "fn/b", next.FunctionID)
}

func TestForEachBody_ALoopMayHaveMoreItemsThanThreads(t *testing.T) {
	wf := newLoopBodyWorkflow(t)

	for range 2 * maxThreadID {
		step := startIteration(t, wf, "a")
		require.True(t, wf.IsCurrentExec(step.FunctionExecID), "its result will find the iteration")
		wf.SetResultFor(step.FunctionExecID, &workflow.FunctionResult{Output: workflow.NewFunctionSuccessOutput(map[string]any{"value": 1})})
		require.Equal(t, map[string]any{"value": 1}, wf.EndForEachIteration(step.ThreadID))
		require.False(t, wf.IsCurrentExec(step.FunctionExecID))
	}
}
