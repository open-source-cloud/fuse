package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// undoGraph is a replayGraph where every node in undo has an undo, "undo/<node>", that reads the output
// "v" of the node as "own". It fails for good the first time, unless change says otherwise.
func undoGraph(t *testing.T, undo []string, change func(*NodeSchema), nodes []string, edges ...string) *Graph {
	t.Helper()
	graph := replayGraph(t, nodes, edges...)
	for _, id := range undo {
		node, err := graph.FindNode(id)
		require.NoError(t, err)
		node.schema.Undo = &UndoConfig{
			Function: "undo/" + id,
			Input:    []InputMapping{{Source: SourceFlow, Variable: id + ".v", MapTo: "own"}},
			Retry:    &RetryPolicy{},
		}
		if change != nil {
			change(node.schema)
		}
		node.undo = newUndoStep(node.schema)
		require.NoError(t, graph.UpdateUndoMetadata(id, &packages.FunctionMetadata{Input: packages.FunctionInputMetadata{CustomParameters: true}}))
	}
	return graph
}

// undoAll undoes the steps as the handler does. A function without a result works.
func undoAll(t *testing.T, wf *Workflow, results map[string][]workflow.FunctionResult) []ran {
	t.Helper()
	var steps []ran
	for attempt := wf.NextUndo(); attempt != nil; attempt = wf.NextUndo() {
		for retry := true; retry; {
			require.Less(t, len(steps), 100)
			steps = append(steps, ran{attempt.FunctionID, attempt.Args})
			result := ok("done")
			if queued := results[attempt.FunctionID]; len(queued) > 0 {
				result, results[attempt.FunctionID] = queued[0], queued[1:]
			}
			progress, known := wf.SetUndoResult(attempt.FunctionExecID, &result)
			require.True(t, known)
			if retry = progress.Retry; retry {
				again, waiting := wf.CurrentUndo()
				require.False(t, waiting)
				require.Equal(t, attempt.FunctionExecID, again.FunctionExecID, "every try has the same exec ID")
				attempt = again
			}
		}
	}
	return steps
}

// afterRestart reads the journal of a workflow in another process.
func afterRestart(t *testing.T, wf *Workflow) *Workflow {
	t.Helper()
	raw, err := json.Marshal(wf.Journal().Entries())
	require.NoError(t, err)
	var entries []JournalEntry
	require.NoError(t, json.Unmarshal(raw, &entries))
	again := New(wf.ID(), wf.Graph(), "default")
	again.Journal().LoadFrom(entries)
	return again
}

var bookNodes = []string{"start", "book", "pay", "mail"}

func failedBooking(t *testing.T, change func(*NodeSchema)) *Workflow {
	t.Helper()
	graph := undoGraph(t, []string{"book", "pay"}, change, bookNodes, "start>book", "book>pay", "pay>mail")
	results := answers(map[string]any{"start": 1, "book": "b-1", "pay": "p-1"})
	results["mail"] = []workflow.FunctionResult{failure()}
	return runSource(t, graph, nil, results)
}

func TestUndo_LastStepFirstAndThenTheError(t *testing.T) {
	wf := failedBooking(t, nil)

	require.True(t, wf.BeginUndo(StateError, "mail", "no server", nil))
	assert.Equal(t, StateRunning, wf.State(), "the workflow does not end before its steps are undone")
	assert.False(t, wf.BeginUndo(StateError, "mail", "again", nil))
	steps := undoAll(t, wf, nil)
	nodeID, reason, counts := wf.EndUndo()

	assert.Equal(t, []ran{{"undo/pay", map[string]any{"own": "p-1"}}, {"undo/book", map[string]any{"own": "b-1"}}}, steps)
	assert.Equal(t, "mail", nodeID)
	assert.Equal(t, "no server", reason)
	assert.Equal(t, UndoCounts{Undone: 2}, counts)
	assert.Equal(t, StateError, wf.State())
}

func TestUndo_NothingToUndo(t *testing.T) {
	without := undoGraph(t, nil, nil, bookNodes, "start>book", "book>pay", "pay>mail")
	early := undoGraph(t, []string{"pay"}, nil, bookNodes, "start>book", "book>pay", "pay>mail")
	for name, graph := range map[string]*Graph{"no undo": without, "the step did not run": early} {
		t.Run(name, func(t *testing.T) {
			results := answers(map[string]any{"start": 1})
			results["book"] = []workflow.FunctionResult{failure()}
			wf := runSource(t, graph, nil, results)
			before := len(wf.Journal().Entries())

			assert.False(t, wf.BeginUndo(StateError, "book", "full", nil))
			assert.Len(t, wf.Journal().Entries(), before)
		})
	}
}

func TestUndo_ParallelBranchesInTheOrderTheyEnded(t *testing.T) {
	graph := undoGraph(t, []string{"a", "b"}, nil, []string{"start", "a", "b", "end"}, "start>a", "start>b", "a>end", "b>end")
	wf := New(workflow.NewID(), graph, "default")
	start := wf.Trigger().(*workflowactions.RunFunctionAction)
	one := ok(1)
	wf.SetResultFor(start.FunctionExecID, &one)
	branches := wf.Next(0).(*workflowactions.RunParallelFunctionsAction).Actions
	for _, i := range []int{1, 0} {
		wf.SetResultFor(branches[i].FunctionExecID, &one)
	}

	require.True(t, wf.BeginUndo(StateCancelled, "", "", nil))
	steps := undoAll(t, wf, nil)
	wf.EndUndo()

	first := wf.nodeOf(branches[0].FunctionExecID)
	second := wf.nodeOf(branches[1].FunctionExecID)
	assert.Equal(t, []string{"undo/" + first, "undo/" + second}, names(steps))
	assert.Equal(t, StateCancelled, wf.State())
}

// loopRun runs a loop of two items whose second item fails.
func loopRun(t *testing.T) *Workflow {
	t.Helper()
	graph := undoGraph(t, []string{"body"}, func(n *NodeSchema) {
		n.Undo.Input = append(n.Undo.Input, InputMapping{Source: SourceFlow, Variable: "loop.item", MapTo: "item"})
	}, []string{"start", "loop", "body", "check"}, "start>loop", "loop?body=each", "body>check")
	wf := New(workflow.NewID(), graph, "default")
	start := wf.Trigger().(*workflowactions.RunFunctionAction)
	one, broken := ok(1), failure()
	wf.SetResultFor(start.FunctionExecID, &one)
	wf.Next(0)
	for _, item := range []string{"x", "y"} {
		body, thread, err := wf.StartForEachIteration("", 0, "loop", map[string]any{"item": item})
		require.NoError(t, err)
		result := ok("made " + item)
		wf.SetResultFor(body.FunctionExecID, &result)
		check := wf.Next(thread).(*workflowactions.RunFunctionAction)
		if item == "x" {
			wf.SetResultFor(check.FunctionExecID, &one)
			continue
		}
		wf.SetResultFor(check.FunctionExecID, &broken)
	}
	return wf
}

func TestUndo_EveryIterationWithItsOwnValues(t *testing.T) {
	want := []ran{
		{"undo/body", map[string]any{"own": "made y", "item": "y"}},
		{"undo/body", map[string]any{"own": "made x", "item": "x"}},
	}

	wf := loopRun(t)
	require.True(t, wf.BeginUndo(StateError, "check", "broken", nil))
	again := afterRestart(t, wf)
	require.True(t, again.ResumeUndo())

	assert.Equal(t, want, undoAll(t, wf, nil))
	assert.Equal(t, want, undoAll(t, again, nil), "the values survive a restart")
}

func TestUndo_FailedStepOnlyWhenItSaysSo(t *testing.T) {
	for _, evenIfFailed := range []bool{false, true} {
		graph := undoGraph(t, []string{"book"}, func(n *NodeSchema) { n.Undo.EvenIfFailed = evenIfFailed },
			[]string{"start", "book"}, "start>book")
		results := answers(map[string]any{"start": 1})
		results["book"] = []workflow.FunctionResult{failure()}
		wf := runSource(t, graph, nil, results)

		assert.Equal(t, evenIfFailed, wf.BeginUndo(StateError, "book", "broken", nil))
	}
}

func TestUndo_StepThatTimedOutIsReportedAndLeftAlone(t *testing.T) {
	graph := undoGraph(t, []string{"book", "pay"}, nil, []string{"start", "book", "pay"}, "start>book", "book>pay")
	wf := runSource(t, graph, nil, answers(map[string]any{"start": 1, "book": "b-1"}))
	wf.SetTimedOut(lastExec(t, wf, "pay"))

	require.True(t, wf.BeginUndo(StateError, "pay", "too slow", nil))
	steps := undoAll(t, wf, nil)
	_, reason, counts := wf.EndUndo()

	assert.Equal(t, []string{"undo/book"}, names(steps))
	assert.Equal(t, UndoCounts{Undone: 1, Unknown: 1}, counts)
	assert.Equal(t, "too slow; not undone, because nobody knows if it did its work: pay", reason)
}

func lastExec(t *testing.T, wf *Workflow, nodeID string) workflow.ExecID {
	t.Helper()
	entries := wf.Journal().Entries()
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type == JournalStepStarted && entries[i].FunctionNodeID == nodeID {
			return workflow.ExecID(entries[i].ExecID)
		}
	}
	require.Fail(t, "step did not start", nodeID)
	return ""
}

func TestUndo_WaitsForAStepThatStillRuns(t *testing.T) {
	graph := undoGraph(t, []string{"book", "pay"}, nil, []string{"start", "book", "pay"}, "start>book", "book>pay")
	result, broken := ok("p-1"), failure()
	tests := []struct {
		name string
		end  func(*Workflow, workflow.ExecID) bool
		want []string
	}{
		{"it worked", func(wf *Workflow, id workflow.ExecID) bool { return wf.EndUndoWait(id, &result) }, []string{"undo/pay", "undo/book"}},
		{"it failed", func(wf *Workflow, id workflow.ExecID) bool { return wf.EndUndoWait(id, &broken) }, []string{"undo/book"}},
		{"nobody knows", (*Workflow).GiveUpUndoWait, []string{"undo/book"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wf := runSource(t, graph, nil, answers(map[string]any{"start": 1, "book": "b-1"}))
			require.True(t, wf.BeginUndo(StateCancelled, "", "", nil))
			waits := wf.UndoWaits()
			require.Len(t, waits, 1)
			assert.Equal(t, lastExec(t, wf, "pay"), waits[0].ExecID)

			assert.True(t, tt.end(wf, waits[0].ExecID))
			assert.False(t, tt.end(wf, waits[0].ExecID), "a second answer counts no more")
			assert.Empty(t, wf.UndoWaits())
			assert.Equal(t, tt.want, names(undoAll(t, wf, nil)))
		})
	}
}

func TestUndo_StepWhoseNextTryWasCalledOffFailed(t *testing.T) {
	graph := undoGraph(t, []string{"book", "pay"}, func(n *NodeSchema) {
		n.Retry = &RetryPolicy{MaxAttempts: 2}
	}, []string{"start", "book", "pay"}, "start>book", "book>pay")
	results := answers(map[string]any{"start": 1, "book": "b-1"})
	results["pay"] = []workflow.FunctionResult{failure()}
	wf := runSource(t, graph, nil, results)

	require.True(t, wf.BeginUndo(StateCancelled, "", "", []string{lastExec(t, wf, "pay").String()}))
	assert.Empty(t, wf.UndoWaits())
	assert.Equal(t, []string{"undo/book"}, names(undoAll(t, wf, nil)))
}

func TestUndo_TriesAgainAndGoesOnAfterOneThatFails(t *testing.T) {
	wf := failedBooking(t, func(n *NodeSchema) {
		n.Undo.Retry = &RetryPolicy{MaxAttempts: 1, Backoff: BackoffConfig{Type: "fixed", InitialInterval: FlexibleDuration(time.Second)}}
	})
	require.True(t, wf.BeginUndo(StateCancelled, "", "", nil))

	steps := undoAll(t, wf, map[string][]workflow.FunctionResult{"undo/pay": {failure(), failure()}, "undo/book": {failure()}})
	nodeID, reason, counts := wf.EndUndo()

	assert.Equal(t, []string{"undo/pay", "undo/pay", "undo/book", "undo/book"}, names(steps))
	assert.Equal(t, UndoCounts{Undone: 1, Failed: 1}, counts)
	assert.Equal(t, StateError, wf.State(), "somebody has to look at what stayed, also after a cancel")
	assert.Equal(t, "pay", nodeID)
	assert.Equal(t, "the workflow was cancelled; could not undo: pay", reason)
}

func TestUndo_RestartDoesNotRepeatWhatIsUndone(t *testing.T) {
	wf := failedBooking(t, nil)
	require.True(t, wf.BeginUndo(StateError, "mail", "no server", nil))
	first := wf.NextUndo()
	done := ok(1)
	_, known := wf.SetUndoResult(first.FunctionExecID, &done)
	require.True(t, known)
	second := wf.NextUndo()
	require.Equal(t, "book", second.NodeID)

	again := afterRestart(t, wf)
	require.True(t, again.ResumeUndo())
	attempt, waiting := again.CurrentUndo()
	require.NotNil(t, attempt)

	assert.Equal(t, 1, again.StepsLeftToUndo())
	assert.False(t, waiting)
	assert.Equal(t, second.FunctionExecID, attempt.FunctionExecID)
	assert.Equal(t, map[string]any{"own": "b-1"}, attempt.Args)
	_, known = again.SetUndoResult(attempt.FunctionExecID, &done)
	require.True(t, known)
	assert.Nil(t, again.NextUndo())
	nodeID, reason, counts := again.EndUndo()
	assert.Equal(t, "mail", nodeID)
	assert.Equal(t, "no server", reason)
	assert.Equal(t, UndoCounts{Undone: 2}, counts)
	assert.False(t, afterRestart(t, again).ResumeUndo(), "an execution that ended is not undone again")
}

func TestUndo_RestartWaitsForAnUndoAcceptedOutside(t *testing.T) {
	wf := failedBooking(t, nil)
	require.True(t, wf.BeginUndo(StateError, "mail", "no server", nil))
	attempt := wf.NextUndo()
	accepted := workflow.NewFunctionResultAsync()
	progress, known := wf.SetUndoResult(attempt.FunctionExecID, &accepted)
	require.True(t, known)
	assert.Equal(t, UndoRunning, progress.Status)
	assert.False(t, progress.Retry)

	again := afterRestart(t, wf)
	require.True(t, again.ResumeUndo())
	same, waiting := again.CurrentUndo()

	assert.True(t, waiting)
	assert.Equal(t, attempt.FunctionExecID, same.FunctionExecID)
}

func TestUndo_RestartGivesUpOnAStepThatRanInTheProcess(t *testing.T) {
	graph := undoGraph(t, []string{"book", "pay"}, nil, []string{"start", "book", "pay"}, "start>book", "book>pay")
	wf := runSource(t, graph, nil, answers(map[string]any{"start": 1, "book": "b-1"}))
	require.True(t, wf.BeginUndo(StateCancelled, "", "", nil))
	require.Len(t, wf.UndoWaits(), 1)

	again := afterRestart(t, wf)
	require.True(t, again.ResumeUndo())

	assert.Empty(t, again.UndoWaits())
	assert.Equal(t, []string{"undo/book"}, names(undoAll(t, again, nil)))
	_, _, counts := again.EndUndo()
	assert.Equal(t, UndoCounts{Undone: 1, Unknown: 1}, counts)
}

func TestUndo_Stop(t *testing.T) {
	wf := failedBooking(t, nil)
	require.True(t, wf.BeginUndo(StateError, "mail", "no server", nil))
	attempt := wf.NextUndo()

	wf.StopUndo()
	late := ok(1)
	_, known := wf.SetUndoResult(attempt.FunctionExecID, &late)
	_, reason, counts := wf.EndUndo()

	assert.False(t, known)
	assert.Equal(t, UndoCounts{Stopped: 2}, counts)
	assert.Equal(t, "no server; not undone, because the undoing was stopped: pay, book", reason)
}

func TestUndo_NoManualRetryAfterIt(t *testing.T) {
	wf := failedBooking(t, nil)
	require.True(t, wf.BeginUndo(StateError, "mail", "no server", nil))
	undoAll(t, wf, nil)
	wf.EndUndo()

	_, err := wf.RetryNode(lastExec(t, wf, "mail"))

	assert.ErrorIs(t, err, ErrUndone)
}

func TestUndo_Trace(t *testing.T) {
	wf := failedBooking(t, func(n *NodeSchema) {
		if n.ID == "pay" {
			n.Undo.Retry = &RetryPolicy{MaxAttempts: 1}
		}
	})
	require.True(t, wf.BeginUndo(StateError, "mail", "no server", nil))
	refused, _ := workflow.NewFunctionResultError(assert.AnError)
	undoAll(t, wf, map[string][]workflow.FunctionResult{"undo/pay": {refused}, "undo/book": {refused}})
	wf.EndUndo()

	trace := BuildTrace("wf", "schema", wf.Journal().Entries())

	require.Len(t, trace.Steps, 4)
	assert.Equal(t, StateError, trace.Status)
	assert.Contains(t, *trace.Error, "could not undo: book")
	book, pay := trace.Steps[1], trace.Steps[2]
	assert.Equal(t, "completed", pay.Status)
	require.NotNil(t, pay.Undo)
	assert.Equal(t, UndoDone, pay.Undo.Status)
	assert.Equal(t, "undo/pay", pay.Undo.Function)
	assert.Equal(t, 2, pay.Undo.Attempt)
	assert.Equal(t, map[string]any{"own": "p-1"}, pay.Undo.Input)
	assert.Equal(t, map[string]any{"v": "done"}, pay.Undo.Output.Data)
	assert.Nil(t, pay.Undo.Error)
	require.NotNil(t, book.Undo)
	assert.Equal(t, UndoFailed, book.Undo.Status)
	assert.Equal(t, assert.AnError.Error(), *book.Undo.Error)
	assert.Nil(t, trace.Steps[0].Undo)
	assert.Nil(t, trace.Steps[3].Undo)
}

func TestUndo_TraceOfAStepLeftAlone(t *testing.T) {
	wf := failedBooking(t, nil)
	require.True(t, wf.BeginUndo(StateError, "mail", "no server", nil))
	attempt := wf.NextUndo()
	wf.StopUndo()
	wf.EndUndo()

	trace := BuildTrace("wf", "schema", wf.Journal().Entries())

	book, pay := trace.Steps[1].Undo, trace.Steps[2].Undo
	assert.Equal(t, UndoStopped, pay.Status)
	assert.Equal(t, attempt.FunctionExecID.String(), pay.ExecID)
	assert.Equal(t, UndoStopped, book.Status)
	assert.Empty(t, book.ExecID)
	assert.Equal(t, "undo/book", book.Function)
	assert.Zero(t, book.Attempt)
}

func undone(t *testing.T, wf *Workflow, results map[string][]workflow.FunctionResult) *Workflow {
	t.Helper()
	require.True(t, wf.BeginUndo(StateError, "mail", "no server", nil))
	undoAll(t, wf, results)
	wf.EndUndo()
	return wf
}

func TestReplay_RunsUndoneStepsAgain(t *testing.T) {
	source := undone(t, failedBooking(t, nil), nil)
	entries := source.Journal().Entries()

	plan, err := PlanReplay(source.Graph(), entries, ReplayOptions{FromFailed: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"book"}, plan.Start, "the first step that was undone")
	assert.Equal(t, []string{"start"}, plan.Reused)
	assert.Equal(t, []string{"book", "pay", "mail"}, plan.Run)

	_, err = PlanReplay(source.Graph(), entries, ReplayOptions{FromNode: "mail"})
	assert.ErrorContains(t, err, `step "mail" would only run after book, which was undone: start from there`)
	_, err = PlanReplay(source.Graph(), entries, ReplayOptions{FromNode: "book", KeepResults: []string{"pay"}})
	assert.ErrorContains(t, err, `step "pay" was undone, so its result cannot be kept`)
}

func TestReplay_ReusesAStepThatCouldNotBeUndone(t *testing.T) {
	source := undone(t, failedBooking(t, nil), map[string][]workflow.FunctionResult{"undo/book": {failure()}})

	plan, err := PlanReplay(source.Graph(), source.Journal().Entries(), ReplayOptions{FromFailed: true})

	require.NoError(t, err)
	assert.Equal(t, []string{"pay"}, plan.Start)
	assert.Equal(t, []string{"start", "book"}, plan.Reused, "what it did is still there")
}

func TestReplay_LoopWithUndoneStepsStartsAgain(t *testing.T) {
	graph := undoGraph(t, []string{"body"}, nil, []string{"start", "loop", "body", "end"}, "start>loop", "loop?body=each", "loop?end=done")
	source := New(workflow.NewID(), graph, "default")
	loop := source.Trigger().(*workflowactions.RunFunctionAction)
	one := ok(1)
	source.SetResultFor(loop.FunctionExecID, &one)
	loop = source.Next(0).(*workflowactions.RunFunctionAction)
	body, _, err := source.StartForEachIteration("", 0, "loop", map[string]any{"item": 1})
	require.NoError(t, err)
	source.SetResultFor(body.FunctionExecID, &one)
	source.CompleteForEach(loop.FunctionExecID, []any{1})
	undone(t, source, nil)

	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromFailed: true})

	require.NoError(t, err)
	assert.Equal(t, []string{"loop"}, plan.Start)
}

func TestReplay_UndoesOnlyTheStepsItRan(t *testing.T) {
	source := undone(t, failedBooking(t, nil), map[string][]workflow.FunctionResult{"undo/book": {failure()}})
	plan, err := PlanReplay(source.Graph(), source.Journal().Entries(), ReplayOptions{FromFailed: true})
	require.NoError(t, err)
	replay := newReplay(source.Graph(), plan)
	results := answers(map[string]any{"pay": "p-2"})
	results["mail"] = []workflow.FunctionResult{failure()}
	assert.Equal(t, []string{"pay", "mail"}, names(drive(t, replay, replay.Start(), results)))

	require.True(t, replay.BeginUndo(StateError, "mail", "no server", nil))

	assert.Equal(t, []ran{{"undo/pay", map[string]any{"own": "p-2"}}}, undoAll(t, replay, nil))
}

func TestGraphSchema_CheckUndo(t *testing.T) {
	step := func(function string, undo UndoConfig) *GraphSchema {
		return &GraphSchema{Nodes: []*NodeSchema{{ID: "a", Function: function, Undo: &undo}}}
	}
	async := []InputMapping{{Source: SourceSchema, MapTo: "async", Value: true}}
	assert.NoError(t, step("x/book", UndoConfig{Function: "x/cancel"}).CheckUndo())
	assert.NoError(t, step("system/subworkflow", UndoConfig{Function: "system/subworkflow"}).CheckUndo())
	for name, schema := range map[string]*GraphSchema{
		"a pause has nothing to undo":      step("system/sleep", UndoConfig{Function: "x/cancel"}),
		"a loop has nothing to undo":       step("system/foreach", UndoConfig{Function: "x/cancel"}),
		"a pause undoes nothing":           step("x/book", UndoConfig{Function: "system/wait"}),
		"an approval undoes nothing":       step("x/book", UndoConfig{Function: approvalFunctionID}),
		"an async sub-workflow has no end": step("x/book", UndoConfig{Function: "system/subworkflow", Input: async}),
	} {
		assert.ErrorIs(t, schema.CheckUndo(), ErrInvalidUndo, name)
	}
}
