package workflow

import (
	"slices"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// replayGraph builds a graph whose nodes take any input. An edge "a>b" passes the output "v" of a
// to the input "v" of b, "a!b" is an onError edge, and "a?b=x" is followed when the output "v" of
// a is x.
func replayGraph(t *testing.T, nodes []string, edges ...string) *Graph {
	t.Helper()
	schema := &GraphSchema{ID: "replay", Name: "replay"}
	conditional := map[string]bool{}
	for _, id := range nodes {
		function := "fn/" + id
		if id == "loop" {
			function = forEachFunctionID
		}
		schema.Nodes = append(schema.Nodes, &NodeSchema{ID: id, Function: function})
	}
	for _, spec := range edges {
		i := slices.IndexFunc([]rune(spec), func(r rune) bool { return r == '>' || r == '!' || r == '?' })
		edge := &EdgeSchema{ID: spec, From: spec[:i], To: spec[i+1:], OnError: spec[i] == '!'}
		if spec[i] == '?' {
			eq := slices.Index([]byte(spec), '=')
			edge.To = spec[i+1 : eq]
			edge.Conditional = &EdgeCondition{Name: spec[eq+1:], Value: spec[eq+1:]}
			conditional[edge.From] = true
		}
		edge.Input = []InputMapping{{Source: SourceFlow, Variable: edge.From + ".v", MapTo: "v"}}
		schema.Edges = append(schema.Edges, edge)
	}
	graph, err := NewGraph(schema)
	require.NoError(t, err)
	for _, id := range nodes {
		metadata := &packages.FunctionMetadata{Input: packages.FunctionInputMetadata{CustomParameters: true}}
		if conditional[id] {
			metadata.Output = packages.FunctionOutputMetadata{ConditionalOutput: true, ConditionalOutputField: "v"}
		}
		if id == "loop" {
			metadata.Output.ConditionalOutputField = "_foreach_phase"
		}
		require.NoError(t, graph.UpdateNodeMetadata(id, metadata))
	}
	return graph
}

func ok(v any) workflow.FunctionResult {
	return workflow.NewFunctionResultSuccessWith(map[string]any{"v": v})
}

func failure() workflow.FunctionResult {
	return workflow.NewFunctionResult(workflow.FunctionError, map[string]any{"v": "broken"})
}

// ran is a step whose function ran, with its input.
type ran struct {
	node  string
	input map[string]any
}

// drive runs a workflow as the handler does. results answers each run of a step; without an answer
// the step stays unfinished.
func drive(t *testing.T, wf *Workflow, action workflowactions.Action, results map[string][]workflow.FunctionResult) []ran {
	t.Helper()
	var steps []ran
	pending := []workflowactions.Action{action}
	for len(pending) > 0 {
		require.Less(t, len(steps), 100)
		next := pending[0]
		pending = pending[1:]
		if parallel, isParallel := next.(*workflowactions.RunParallelFunctionsAction); isParallel {
			for _, a := range parallel.Actions {
				pending = append(pending, a)
			}
			continue
		}
		step, isRun := next.(*workflowactions.RunFunctionAction)
		if !isRun {
			continue
		}
		if following, reused := wf.CompleteReused(step.FunctionExecID); reused {
			pending = append(pending, following)
			continue
		}
		node := wf.nodeOf(step.FunctionExecID)
		steps = append(steps, ran{node, step.Args})
		if len(results[node]) == 0 {
			continue
		}
		result := results[node][0]
		results[node] = results[node][1:]
		wf.SetResultFor(step.FunctionExecID, &result)
		following := wf.Next
		if result.Output.Status != workflow.FunctionSuccess {
			following = func(thread uint16) workflowactions.Action { return wf.HandleNodeFailure(thread, step.FunctionExecID) }
		}
		if a := following(step.ThreadID); a != nil {
			pending = append(pending, a)
		}
	}
	return steps
}

func runSource(t *testing.T, graph *Graph, input map[string]any, results map[string][]workflow.FunctionResult) *Workflow {
	t.Helper()
	wf := New(workflow.NewID(), graph, "default")
	wf.SetTriggerInput(input)
	drive(t, wf, wf.Trigger(), results)
	return wf
}

func newReplay(graph *Graph, plan *ReplayPlan) *Workflow {
	wf := New(workflow.NewID(), graph, "default")
	wf.Journal().LoadFrom(slices.Clone(plan.Entries))
	return wf
}

func names(steps []ran) []string {
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, s.node)
	}
	return out
}

func answers(pairs map[string]any) map[string][]workflow.FunctionResult {
	out := map[string][]workflow.FunctionResult{}
	for node, v := range pairs {
		out[node] = []workflow.FunctionResult{ok(v)}
	}
	return out
}

func TestReplay_FromAStepReusesWhatCameBefore(t *testing.T) {
	graph := replayGraph(t, []string{"start", "download", "rule", "mail"}, "start>download", "download>rule", "rule>mail")
	source := runSource(t, graph, map[string]any{"day": "1"}, answers(map[string]any{"start": 1, "download": "file", "rule": "old", "mail": 1}))

	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "rule", Input: map[string]any{"limit": 5}})
	require.NoError(t, err)
	assert.Equal(t, []string{"rule"}, plan.Start)
	assert.Equal(t, []string{"start", "download"}, plan.Reused)
	assert.Equal(t, []string{"rule", "mail"}, plan.Run)

	wf := newReplay(graph, plan)
	steps := drive(t, wf, wf.Start(), answers(map[string]any{"rule": "new", "mail": 1}))

	assert.Equal(t, []ran{
		{"rule", map[string]any{"v": "file", "limit": 5}},
		{"mail", map[string]any{"v": "new"}},
	}, steps)
	assert.True(t, wf.AllThreadsFinished())
}

func TestReplay_FromTheTriggerWithChangedInput(t *testing.T) {
	graph := replayGraph(t, []string{"start", "rule"}, "start>rule")
	source := runSource(t, graph, map[string]any{"day": "1", "kind": "a"}, answers(map[string]any{"start": 1, "rule": 1}))

	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{Input: map[string]any{"day": "2"}})
	require.NoError(t, err)

	wf := newReplay(graph, plan)
	steps := drive(t, wf, wf.Start(), nil)
	assert.Equal(t, []ran{{"start", map[string]any{"day": "2", "kind": "a"}}}, steps)
	assert.Empty(t, plan.Reused)
}

func TestReplay_FromFailedReusesParallelBranches(t *testing.T) {
	graph := replayGraph(t, []string{"start", "a", "b", "join", "end"}, "start>a", "start>b", "a>join", "b>join", "join>end")
	source := runSource(t, graph, nil, map[string][]workflow.FunctionResult{"start": {ok(1)}, "a": {ok("a")}, "b": {failure()}})

	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromFailed: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, plan.Start)
	assert.ElementsMatch(t, []string{"start", "a"}, plan.Reused)

	wf := newReplay(graph, plan)
	steps := drive(t, wf, wf.Start(), answers(map[string]any{"b": "b", "join": 1, "end": 1}))
	assert.Equal(t, []string{"b", "join", "end"}, names(steps))
}

func TestReplay_KeepsAHandledFailureOnItsPath(t *testing.T) {
	graph := replayGraph(t, []string{"start", "try", "rescue", "end"}, "start>try", "try!rescue", "try>end", "rescue>end")
	source := runSource(t, graph, nil, map[string][]workflow.FunctionResult{"start": {ok(1)}, "try": {failure()}, "rescue": {ok(1)}, "end": {ok(1)}})

	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "rescue"})
	require.NoError(t, err)

	assert.Equal(t, []string{"start", "try"}, plan.Reused)
	wf := newReplay(graph, plan)
	assert.Equal(t, "rescue", names(drive(t, wf, wf.Start(), nil))[0])
}

func TestReplay_KeepResultsSkipsAStepAfterTheStart(t *testing.T) {
	graph := replayGraph(t, []string{"start", "rule", "mail", "save"}, "start>rule", "rule>mail", "mail>save")
	source := runSource(t, graph, nil, answers(map[string]any{"start": 1, "rule": 1, "mail": "sent", "save": 1}))

	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "rule", KeepResults: []string{"mail"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"rule", "save"}, plan.Run)

	wf := newReplay(graph, plan)
	steps := drive(t, wf, wf.Start(), answers(map[string]any{"rule": 2, "save": 1}))
	assert.Equal(t, []ran{{"rule", map[string]any{"v": 1}}, {"save", map[string]any{"v": "sent"}}}, steps)
}

func TestReplay_InsideACycleStartsAtTheLastRunOfTheStep(t *testing.T) {
	graph := replayGraph(t, []string{"start", "check", "work", "end"},
		"start>check", "check?work=more", "check?end=stop", "work>check")
	source := runSource(t, graph, nil, map[string][]workflow.FunctionResult{
		"start": {ok(1)}, "check": {ok("more"), ok("more"), ok("stop")}, "work": {ok(1), ok(2)}, "end": {ok(1)},
	})

	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "work"})
	require.NoError(t, err)
	assert.Equal(t, []string{"start", "check"}, plan.Reused)
	assert.Equal(t, []string{"check", "work", "end"}, plan.Run)

	wf := newReplay(graph, plan)
	steps := drive(t, wf, wf.Start(), map[string][]workflow.FunctionResult{"work": {ok(3)}, "check": {ok("stop")}, "end": {ok(1)}})
	assert.Equal(t, []string{"work", "check", "end"}, names(steps), "after the start the cycle runs again")
}

func TestReplay_ANewerVersion(t *testing.T) {
	old := replayGraph(t, []string{"start", "a", "b"}, "start>a", "a>b")
	source := runSource(t, old, nil, answers(map[string]any{"start": 1, "a": "saved", "b": 1}))

	t.Run("new steps after the start run", func(t *testing.T) {
		graph := replayGraph(t, []string{"start", "a", "b", "c"}, "start>a", "a>b", "b>c")
		plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "b"})
		require.NoError(t, err)
		assert.Equal(t, []string{"b", "c"}, plan.Run)
	})
	t.Run("a new step before the start is named", func(t *testing.T) {
		graph := replayGraph(t, []string{"start", "new", "a", "b"}, "start>new", "new>a", "a>b")
		_, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "b"})
		require.ErrorIs(t, err, ErrReplayInvalid)
		assert.ErrorContains(t, err, "after new")
	})
	t.Run("what follows a new step on another branch runs again", func(t *testing.T) {
		from := replayGraph(t, []string{"start", "a", "x", "b"}, "start>a", "start>x", "a>b")
		run := runSource(t, from, nil, answers(map[string]any{"start": 1, "a": 1, "x": 1, "b": 1}))
		graph := replayGraph(t, []string{"start", "a", "new", "x", "b"}, "start>a", "start>new", "new>x", "a>b")
		plan, err := PlanReplay(graph, run.Journal().Entries(), ReplayOptions{FromNode: "b"})
		require.NoError(t, err)
		assert.Equal(t, []string{"new", "x", "b"}, plan.Run)
	})
	t.Run("a removed step is refused", func(t *testing.T) {
		graph := replayGraph(t, []string{"start", "a"}, "start>a")
		_, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "b"})
		assert.ErrorIs(t, err, ErrReplayInvalid)
	})
}

func TestReplay_ALoopIsReusedOrRunsWhole(t *testing.T) {
	graph := replayGraph(t, []string{"start", "loop", "body", "end"}, "start>loop", "loop?body=each", "loop?end=done")
	graph.schema.Edges[2].Input = []InputMapping{{Source: SourceFlow, Variable: "body.v", MapTo: "last"}}
	source := New(workflow.NewID(), graph, "default")
	loop := source.Trigger().(*workflowactions.RunFunctionAction)
	started := ok(1)
	source.SetResultFor(loop.FunctionExecID, &started)
	loop = source.Next(0).(*workflowactions.RunFunctionAction)
	body, _, err := source.StartForEachIteration("", 0, "loop", map[string]any{"item": 1})
	require.NoError(t, err)
	item := ok("last item")
	source.SetResultFor(body.FunctionExecID, &item)
	unfinished := source.Journal().Entries()
	source.CompleteForEach(loop.FunctionExecID, []any{"last item"})
	source.Next(0)

	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "end"})
	require.NoError(t, err)
	assert.Equal(t, []string{"start", "loop"}, plan.Reused)
	wf := newReplay(graph, plan)
	assert.Equal(t, []ran{{"end", map[string]any{"last": "last item"}}}, drive(t, wf, wf.Start(), nil))

	plan, err = PlanReplay(graph, unfinished, ReplayOptions{FromFailed: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"loop"}, plan.Start, "an unfinished loop starts from its first item")

	_, err = PlanReplay(graph, unfinished, ReplayOptions{FromNode: "body"})
	assert.ErrorContains(t, err, `inside the loop "loop"`)
}

func TestReplay_AnAcceptedAsyncStepIsNotAResult(t *testing.T) {
	graph := replayGraph(t, []string{"start", "slow", "end"}, "start>slow", "slow>end")
	source := New(workflow.NewID(), graph, "default")
	step := source.Trigger().(*workflowactions.RunFunctionAction)
	started, accepted := ok(1), workflow.NewFunctionResultAsync()
	source.SetResultFor(step.FunctionExecID, &started)
	step = source.Next(0).(*workflowactions.RunFunctionAction)
	source.SetResultFor(step.FunctionExecID, &accepted)

	_, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "end"})
	assert.ErrorContains(t, err, "after slow")
}

func TestReplay_ResumesAfterACrash(t *testing.T) {
	graph := replayGraph(t, []string{"start", "a", "b", "mail"}, "start>a", "a>b", "b>mail")
	source := runSource(t, graph, nil, answers(map[string]any{"start": 1, "a": 1, "b": 1, "mail": "sent"}))
	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{
		FromNode: "b", Input: map[string]any{"x": 1}, KeepResults: []string{"mail"},
	})
	require.NoError(t, err)
	first := newReplay(graph, plan)
	drive(t, first, first.Start(), nil)

	// Act: another node loads the journal while b runs.
	second := New(workflow.NewID(), graph, "default")
	second.Journal().LoadFrom(first.Journal().Entries())
	steps := drive(t, second, second.Start(), answers(map[string]any{"b": 2}))

	assert.Equal(t, []ran{{"b", map[string]any{"v": 1, "x": 1}}}, steps, "mail still uses its saved result")
	assert.True(t, second.AllThreadsFinished())
}

func TestReplay_OfAReplay(t *testing.T) {
	graph := replayGraph(t, []string{"start", "a", "b"}, "start>a", "a>b")
	source := runSource(t, graph, map[string]any{"day": "1"}, answers(map[string]any{"start": 1, "a": "saved", "b": 1}))
	plan, err := PlanReplay(graph, source.Journal().Entries(), ReplayOptions{FromNode: "b"})
	require.NoError(t, err)
	replay := newReplay(graph, plan)
	drive(t, replay, replay.Start(), map[string][]workflow.FunctionResult{"b": {failure()}})

	plan, err = PlanReplay(graph, replay.Journal().Entries(), ReplayOptions{FromFailed: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"start", "a"}, plan.Reused)
	assert.Equal(t, map[string]any{"day": "1"}, plan.Entries[0].Input)
}

func TestPlanReplay_Refuses(t *testing.T) {
	graph := replayGraph(t, []string{"start", "yes", "no"}, "start?yes=y", "start?no=n")
	require.NoError(t, graph.UpdateNodeMetadata("yes", &packages.FunctionMetadata{
		Input: packages.FunctionInputMetadata{Parameters: map[string]workflow.ParameterSchema{"v": {Name: "v", Type: "string"}}},
	}))
	source := runSource(t, graph, nil, answers(map[string]any{"start": "y", "yes": 1}))

	for name, test := range map[string]struct {
		opts ReplayOptions
		want string
	}{
		"both starts":            {ReplayOptions{FromNode: "yes", FromFailed: true}, "not both"},
		"input for failed steps": {ReplayOptions{FromFailed: true, Input: map[string]any{"v": 1}}, "one step"},
		"an unknown step":        {ReplayOptions{FromNode: "gone"}, `no step "gone"`},
		"the path not taken":     {ReplayOptions{FromNode: "no"}, "do not lead to step"},
		"nothing failed":         {ReplayOptions{FromFailed: true}, "no step of the execution failed"},
		"keeping the start":      {ReplayOptions{FromNode: "yes", KeepResults: []string{"yes"}}, "cannot be kept"},
		"keeping the trigger":    {ReplayOptions{KeepResults: []string{"start"}}, "cannot be kept"},
		"nothing to keep":        {ReplayOptions{KeepResults: []string{"no"}}, "no saved result"},
		"an unknown input":       {ReplayOptions{FromNode: "yes", Input: map[string]any{"w": 1}}, `no input "w"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := PlanReplay(graph, source.Journal().Entries(), test.opts)
			require.ErrorIs(t, err, ErrReplayInvalid)
			assert.ErrorContains(t, err, test.want)
		})
	}
}

// A mapping gives sum a value of the wrong type (ADR-0064). The replay repairs the input, or keeps
// the result the step had on an earlier version.
func TestReplay_InputOfTheWrongType(t *testing.T) {
	source := inputErrorWorkflow(t, fromStartOut("count"), false)
	action := runToSum(t, source, map[string]any{"out": "five"})
	require.NotEmpty(t, source.InputError(action.FunctionExecID))
	journal := source.Journal().Entries()

	next := func(entries []JournalEntry, opts ReplayOptions) (*Workflow, *workflowactions.RunFunctionAction) {
		plan, err := PlanReplay(source.Graph(), entries, opts)
		require.NoError(t, err)
		wf := newReplay(source.Graph(), plan)
		start := wf.Start().(*workflowactions.RunFunctionAction)
		sum, reused := wf.CompleteReused(start.FunctionExecID)
		require.True(t, reused)
		return wf, sum.(*workflowactions.RunFunctionAction)
	}

	wf, sum := next(journal, ReplayOptions{FromNode: "sum", Input: map[string]any{"count": 5}})
	assert.Empty(t, wf.InputError(sum.FunctionExecID))
	assert.Equal(t, 5, sum.Args["count"])

	wf, sum = next(journal, ReplayOptions{FromNode: "sum", Input: map[string]any{"name": "x"}})
	assert.NotEmpty(t, wf.InputError(sum.FunctionExecID), "another input does not repair it")

	result := workflow.NewFunctionResultSuccessWith(nil)
	source.SetResultFor(action.FunctionExecID, &result)
	wf, sum = next(source.Journal().Entries(), ReplayOptions{FromNode: "rescue"})
	assert.Empty(t, wf.InputError(sum.FunctionExecID), "a step that does not run needs no input")
}

// An accepted execution has its input in the journal before its first step.
func TestReplay_OfAnAcceptedExecution(t *testing.T) {
	graph := replayGraph(t, []string{"start", "rule"}, "start>rule")
	accepted := New(workflow.NewID(), graph, "default")
	accepted.Accept(map[string]any{"day": "1", "kind": "a"})
	replayInput := func() []ran {
		plan, err := PlanReplay(graph, accepted.Journal().Entries(), ReplayOptions{Input: map[string]any{"day": "2"}})
		require.NoError(t, err)
		wf := newReplay(graph, plan)
		return drive(t, wf, wf.Start(), nil)
	}
	want := []ran{{"start", map[string]any{"day": "2", "kind": "a"}}}

	assert.Equal(t, want, replayInput(), "it was cancelled before it started")

	drive(t, accepted, accepted.Start(), answers(map[string]any{"start": 1, "rule": 1}))
	assert.Equal(t, want, replayInput(), "it finished")
}
