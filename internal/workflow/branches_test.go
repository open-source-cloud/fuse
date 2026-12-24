package workflow_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type branchCase struct {
	name string
	// edges are "from>to", with the condition after a colon: a value the label must have, "?expr" for
	// an expression, "*" for the default edge, "!" for onError. "name=value" names the condition.
	edges string
	// plain has the nodes whose function does not support conditions.
	plain string
	want  string // the nodes that run, sorted, each once
}

// Every node returns the label "x".
var branchCases = []branchCase{
	{name: "one without a condition and one that matches", edges: "c>a c>b:x a>j b>j", want: "a b c j"},
	{name: "one without a condition and one that does not match", edges: "c>a c>b:y a>j b>j", want: "a c j"},
	{name: "different names, both match", edges: "c>a:one=x c>b:two=x a>j b>j", want: "a b c j"},
	{name: "same name, both match", edges: "c>a:one=x c>b:one=x a>j b>j", want: "a b c j"},
	{name: "same name, one matches", edges: "c>a:one=x c>b:one=y a>j b>j", want: "a c j"},
	{name: "different names, one matches", edges: "c>a:one=x c>b:two=y a>j b>j", want: "a c j"},
	{name: "expressions, both match", edges: `c>a:?c.label=="x" c>b:?c.label!="y" a>j b>j`, want: "a b c j"},
	{name: "expressions, one matches", edges: `c>a:?c.label=="x" c>b:?c.label=="y" a>j b>j`, want: "a c j"},
	{name: "default edge not needed", edges: "c>a:x c>b:* a>j b>j", want: "a c j"},
	{name: "default edge used", edges: "c>a:y c>b:* a>j b>j", want: "b c j"},
	{name: "nothing matches", edges: "c>a:one=y c>b:two=z a>j b>j", want: "c"},
	{name: "three branches, two match", edges: "c>a c>b:x c>d:y a>j b>j d>j", want: "a b c j"},
	{name: "branches that do not join", edges: "c>a c>b:x a>d b>e", want: "a b c d e"},
	{name: "a branch goes straight to the join", edges: "c>a c>j:x a>j", want: "a c j"},
	{name: "both edges go to the same node", edges: "c>a:one=x c>a:two=x a>b", want: "a b c"},
	{name: "a branch ends before the join", edges: "s>c s>b c>a:y c>d:x a>j b>j", want: "b c d j s"},
	{name: "either branch, inside a fork", edges: "s>c s>b c>a:one=x c>d:one=y a>k d>k k>j b>j", want: "a b c j k s"},
	{name: "a matching fork inside a branch", edges: "s>c s>b c>a c>d:x a>k d>k k>j b>j", want: "a b c d j k s"},
	{name: "a join after a join", edges: "c>a c>b:x a>j b>j j>d j>e:x d>k e>k", want: "a b c d e j k"},
	{name: "function without conditions follows every edge", edges: "c>a:one=x c>b:two=y a>j b>j", plain: "c", want: "a b c j"},
	{name: "error edge beside conditions", edges: "c>a c>b:x c>e:! a>j b>j", want: "a b c j"},
}

func branchGraph(t *testing.T, tc branchCase) *workflow.Graph {
	t.Helper()
	schema := &workflow.GraphSchema{ID: "branches", Name: "branches"}
	var ids []string
	for i, spec := range strings.Fields(tc.edges) {
		ends, cond, _ := strings.Cut(spec, ":")
		from, to, _ := strings.Cut(ends, ">")
		for _, id := range []string{from, to} {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
				schema.Nodes = append(schema.Nodes, &workflow.NodeSchema{ID: id, Function: "test/" + id})
			}
		}
		edge := &workflow.EdgeSchema{ID: fmt.Sprintf("e%d", i), From: from, To: to}
		switch {
		case cond == "":
		case cond == "!":
			edge.OnError = true
		case cond == "*":
			edge.Conditional = &workflow.EdgeCondition{Name: "otherwise", Type: workflow.ConditionDefault}
		case cond[0] == '?':
			edge.Conditional = &workflow.EdgeCondition{Name: cond, Type: workflow.ConditionExpression, Expression: cond[1:]}
		default:
			name, value, named := strings.Cut(cond, "=")
			if !named {
				value = cond
			}
			edge.Conditional = &workflow.EdgeCondition{Name: name, Value: value}
		}
		schema.Edges = append(schema.Edges, edge)
	}
	graph, err := workflow.NewGraph(schema)
	require.NoError(t, err)
	for _, id := range ids {
		require.NoError(t, graph.UpdateNodeMetadata(id, &packages.FunctionMetadata{
			Output: packages.FunctionOutputMetadata{
				ConditionalOutput:      !strings.Contains(tc.plain, id),
				ConditionalOutputField: "label",
			},
		}))
	}
	return graph
}

// branchRun runs a workflow by hand. The engine restarts after restartAfter results, and lastFirst
// answers the newest step first.
type branchRun struct {
	wf      *workflow.Workflow
	pending []*workflowactions.RunFunctionAction
	runs    map[string]int
	results int
}

func (r *branchRun) take(action workflowactions.Action) {
	switch a := action.(type) {
	case *workflowactions.RunFunctionAction:
		r.pending = append(r.pending, a)
	case *workflowactions.RunParallelFunctionsAction:
		r.pending = append(r.pending, a.Actions...)
	}
}

func runBranches(t *testing.T, tc branchCase, lastFirst bool, restartAfter int) *branchRun {
	t.Helper()
	r := &branchRun{wf: workflow.New(pkgwf.NewID(), branchGraph(t, tc), ""), runs: map[string]int{}}
	r.take(r.wf.Trigger())
	for len(r.pending) > 0 {
		i := 0
		if lastFirst {
			i = len(r.pending) - 1
		}
		step := r.pending[i]
		r.pending = slices.Delete(r.pending, i, i+1)
		require.True(t, r.wf.IsCurrentExec(step.FunctionExecID), "the result of %s is ignored as late", step.FunctionID)
		r.runs[strings.TrimPrefix(step.FunctionID, "test/")]++
		result := pkgwf.NewFunctionResultSuccessWith(map[string]any{"label": "x"})
		r.wf.SetResultFor(step.FunctionExecID, &result)
		r.take(r.wf.Next(step.ThreadID))
		r.results++
		if r.results == restartAfter {
			resumed := workflow.New(r.wf.ID(), branchGraph(t, tc), "")
			resumed.Journal().LoadFrom(r.wf.Journal().Entries())
			r.wf, r.pending = resumed, nil
			r.take(resumed.Resume())
		}
		require.Less(t, r.results, 50, "the workflow does not end")
	}
	return r
}

func TestBranches_RunAndJoin(t *testing.T) {
	for _, tc := range branchCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, lastFirst := range []bool{false, true} {
				for restartAfter := range len(strings.Fields(tc.want)) + 1 {
					r := runBranches(t, tc, lastFirst, restartAfter)

					where := fmt.Sprintf("newest first: %v, restart after %d results", lastFirst, restartAfter)
					want := map[string]int{}
					for _, id := range strings.Fields(tc.want) {
						want[id] = 1
					}
					assert.Equal(t, want, r.runs, where)
					assert.True(t, r.wf.AllThreadsFinished(), where)
				}
			}
		})
	}
}

// The thread numbers are part of a journal, so a graph must get the same ones on every load.
func TestBranches_ThreadsAreStable(t *testing.T) {
	for _, tc := range branchCases {
		threads := func() map[string]uint16 {
			graph := branchGraph(t, tc)
			numbers := map[string]uint16{}
			for _, node := range graph.Schema().Nodes {
				found, err := graph.FindNode(node.ID)
				require.NoError(t, err)
				numbers[node.ID] = found.Thread()
			}
			return numbers
		}
		first := threads()
		for range 20 {
			require.True(t, maps.Equal(first, threads()), tc.name)
		}
	}
}

// A join gets the inputs of the branches that ran, and none from the ones that did not.
func TestBranches_JoinInputs(t *testing.T) {
	tests := []struct{ edges, want string }{
		{"c>a c>b:x a>j b>j", "a b"},
		{"c>a:one=x c>b:one=y a>j b>j", "a"},
	}
	for _, tt := range tests {
		t.Run(tt.edges, func(t *testing.T) {
			tc := branchCase{edges: tt.edges}
			graph := branchGraph(t, tc)
			for i, edge := range graph.Schema().Edges {
				if edge.To == "j" {
					schema := graph.Schema()
					schema.Edges[i].Input = []workflow.InputMapping{
						{Source: workflow.SourceSchema, Value: edge.From, MapTo: "from-" + edge.From},
					}
					var err error
					graph, err = workflow.NewGraph(&schema)
					require.NoError(t, err)
				}
			}
			for _, node := range graph.Schema().Nodes {
				require.NoError(t, graph.UpdateNodeMetadata(node.ID, &packages.FunctionMetadata{
					Input:  packages.FunctionInputMetadata{CustomParameters: true},
					Output: packages.FunctionOutputMetadata{ConditionalOutput: true, ConditionalOutputField: "label"},
				}))
			}
			r := &branchRun{wf: workflow.New(pkgwf.NewID(), graph, "")}
			r.take(r.wf.Trigger())

			var args map[string]any
			for len(r.pending) > 0 {
				step := r.pending[0]
				r.pending = r.pending[1:]
				args = step.Args
				result := pkgwf.NewFunctionResultSuccessWith(map[string]any{"label": "x"})
				r.wf.SetResultFor(step.FunctionExecID, &result)
				r.take(r.wf.Next(step.ThreadID))
			}

			want := map[string]any{}
			for _, from := range strings.Fields(tt.want) {
				want["from-"+from] = from
			}
			assert.Equal(t, want, args)
		})
	}
}

// The conditions of this loop are on a function that ignores them, so only the engine can end it.
func TestBranches_LoopWithIgnoredConditionsEnds(t *testing.T) {
	tc := branchCase{edges: "c>a:one=x c>b:one=x c>k:two=y k>c", plain: "c"}
	r := &branchRun{wf: workflow.New(pkgwf.NewID(), branchGraph(t, tc), "")}
	r.take(r.wf.Trigger())
	for steps := 0; len(r.pending) > 0; steps++ {
		require.Less(t, steps, 20, "the workflow does not end")
		step := r.pending[0]
		r.pending = r.pending[1:]
		if !r.wf.IsCurrentExec(step.FunctionExecID) {
			continue // the engine ignores this result
		}
		result := pkgwf.NewFunctionResultSuccess()
		r.wf.SetResultFor(step.FunctionExecID, &result)
		r.take(r.wf.Next(step.ThreadID))
	}
	assert.True(t, r.wf.AllThreadsFinished())
}

// A loop that its condition ends: the node returns "x" twice and then "y".
func TestBranches_LoopBesideABranchRunsUntilItsConditionStops(t *testing.T) {
	tc := branchCase{edges: "s>c c>a:x c>c2:x c2>c c>e:y"}
	r := &branchRun{wf: workflow.New(pkgwf.NewID(), branchGraph(t, tc), ""), runs: map[string]int{}}
	r.take(r.wf.Trigger())
	for steps := 0; len(r.pending) > 0; steps++ {
		require.Less(t, steps, 20, "the workflow does not end")
		step := r.pending[0]
		r.pending = r.pending[1:]
		id := strings.TrimPrefix(step.FunctionID, "test/")
		r.runs[id]++
		label := "x"
		if r.runs["c"] > 2 {
			label = "y"
		}
		result := pkgwf.NewFunctionResultSuccessWith(map[string]any{"label": label})
		r.wf.SetResultFor(step.FunctionExecID, &result)
		r.take(r.wf.Next(step.ThreadID))
	}
	assert.Equal(t, 3, r.runs["c"])
	assert.Equal(t, 1, r.runs["e"])
	assert.True(t, r.wf.AllThreadsFinished())
}
