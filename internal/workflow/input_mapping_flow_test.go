package workflow

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/pkg/store"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

const (
	testFuncLogicRand     = "fuse/pkg/logic/rand"
	testVarLogicRand1Rand = "logic-rand-1.rand"
)

func TestInputMapping_SourceFlow_sliceDestinationValidatesUpstreamScalar(t *testing.T) {
	sumMeta := &packages.FunctionMetadata{
		Input: packages.FunctionInputMetadata{
			CustomParameters: false,
			Parameters: map[string]pkgworkflow.ParameterSchema{
				"values": {Name: "values", Type: "[]float64", Required: true},
			},
		},
	}
	randMeta := &packages.FunctionMetadata{
		Output: packages.FunctionOutputMetadata{
			Parameters: map[string]pkgworkflow.ParameterSchema{
				"rand": {Name: "rand", Type: "int"},
			},
		},
	}

	sumNode := &Node{
		schema:           &NodeSchema{ID: "logic-sum", Function: "fuse/pkg/logic/sum"},
		functionMetadata: sumMeta,
	}
	randNode := &Node{
		schema:           &NodeSchema{ID: "logic-rand-1", Function: testFuncLogicRand},
		functionMetadata: randMeta,
	}

	edge := &Edge{
		id:     "e1",
		from:   randNode,
		to:     sumNode,
		schema: &EdgeSchema{ID: "e1"},
	}
	edge.schema.Input = []InputMapping{{
		Source:   SourceFlow,
		Variable: testVarLogicRand1Rand,
		MapTo:    "values",
	}}

	out := store.New()
	out.Set(testVarLogicRand1Rand, 42)

	wf := &Workflow{aggregatedOutput: out}
	args, err := wf.inputMapping(edge, edge.Input())
	require.NoError(t, err)

	val, ok := args["values"].([]float64)
	require.True(t, ok, "got %T", args["values"])
	require.Len(t, val, 1)
	require.InEpsilon(t, 42.0, val[0], 0.001)
}

func TestResolveJoinInputs_parallelRandToSum_mergesFloat64Slice(t *testing.T) {
	sumMeta := &packages.FunctionMetadata{
		Input: packages.FunctionInputMetadata{
			CustomParameters: false,
			Parameters: map[string]pkgworkflow.ParameterSchema{
				"values": {Name: "values", Type: "[]float64", Required: true},
			},
		},
	}
	randMeta := &packages.FunctionMetadata{
		Output: packages.FunctionOutputMetadata{
			Parameters: map[string]pkgworkflow.ParameterSchema{
				"rand": {Name: "rand", Type: "int"},
			},
		},
	}

	sumNode := &Node{
		schema:           &NodeSchema{ID: "logic-sum", Function: "fuse/pkg/logic/sum"},
		functionMetadata: sumMeta,
	}
	r1 := &Node{
		schema:           &NodeSchema{ID: "logic-rand-1", Function: testFuncLogicRand},
		functionMetadata: randMeta,
		thread:           1,
	}
	r2 := &Node{
		schema:           &NodeSchema{ID: "logic-rand-2", Function: testFuncLogicRand},
		functionMetadata: randMeta,
		thread:           2,
	}

	e1 := &Edge{id: "e1", from: r1, to: sumNode, schema: &EdgeSchema{
		ID: "e1",
		Input: []InputMapping{{
			Source: SourceFlow, Variable: testVarLogicRand1Rand, MapTo: "values",
		}},
	}}
	e2 := &Edge{id: "e2", from: r2, to: sumNode, schema: &EdgeSchema{
		ID: "e2",
		Input: []InputMapping{{
			Source: SourceFlow, Variable: "logic-rand-2.rand", MapTo: "values",
		}},
	}}
	sumNode.AddInputEdge(e1)
	sumNode.AddInputEdge(e2)

	out := store.New()
	out.Set(testVarLogicRand1Rand, 10)
	out.Set("logic-rand-2.rand", 32)

	wf := &Workflow{aggregatedOutput: out}
	merged, err := wf.resolveJoinInputs(sumNode)
	require.NoError(t, err)

	val, ok := merged["values"].([]float64)
	require.True(t, ok, "got %T", merged["values"])
	require.Len(t, val, 2)
	require.InEpsilon(t, 10.0, val[0], 0.001)
	require.InEpsilon(t, 32.0, val[1], 0.001)
}

// rowsEdge links a node with a "rows" output of type []any to one with an "items" input of the
// same type, and maps each variable to items.
func rowsEdge(variables ...string) *Edge {
	node := func(id string, meta *packages.FunctionMetadata) *Node {
		return &Node{schema: &NodeSchema{ID: id, Function: id}, functionMetadata: meta}
	}
	edge := &Edge{
		id: "e1",
		from: node("read", &packages.FunctionMetadata{Output: packages.FunctionOutputMetadata{
			Parameters: map[string]pkgworkflow.ParameterSchema{
				"rows": {Name: "rows", Type: "[]any"},
				"more": {Name: "more", Type: "[]any"},
			},
		}}),
		to: node("loop", &packages.FunctionMetadata{Input: packages.FunctionInputMetadata{
			Parameters: map[string]pkgworkflow.ParameterSchema{
				"items": {Name: "items", Type: "[]any", Required: true},
			},
		}}),
		schema: &EdgeSchema{ID: "e1"},
	}
	for _, v := range variables {
		edge.schema.Input = append(edge.schema.Input, InputMapping{Source: SourceFlow, Variable: v, MapTo: "items"})
	}
	return edge
}

func TestInputMapping_SourceFlow_listOfAny(t *testing.T) {
	rows := make([]any, 0, 4) // spare capacity: a careless append would write into it
	rows = append(rows, map[string]any{"name": "Ana"}, "text", 3)
	out := store.New()
	out.Set("read.rows", rows)
	out.Set("read.more", []any{"last"})
	wf := &Workflow{aggregatedOutput: out}

	edge := rowsEdge("read.rows", "read.more")
	args, err := wf.inputMapping(edge, edge.Input())
	require.NoError(t, err)

	require.Equal(t, []any{map[string]any{"name": "Ana"}, "text", 3, "last"}, args["items"])
	require.Nil(t, rows[:4][3], "the upstream output must not change")
}

func TestInputMapping_SourceFlow_missingListStaysMissing(t *testing.T) {
	out := store.New()
	out.Set("read.more", []any{1})
	wf := &Workflow{aggregatedOutput: out}

	edge := rowsEdge("read.rows")
	args, err := wf.inputMapping(edge, edge.Input())
	require.NoError(t, err)
	require.NotContains(t, args, "items")

	edge = rowsEdge("read.more", "read.rows")
	args, err = wf.inputMapping(edge, edge.Input())
	require.NoError(t, err)
	require.Equal(t, []any{1}, args["items"])
}

func TestInputMapping_SourceFlow_readsANodeBeforeThePreviousOne(t *testing.T) {
	graph, err := NewGraph(&GraphSchema{
		ID: "older-node", Name: "older node",
		Nodes: []*NodeSchema{{ID: "write", Function: "fn/write"}, {ID: "check", Function: "fn/check"}, {ID: "send", Function: "fn/send"}},
		Edges: []*EdgeSchema{
			{ID: "e1", From: "write", To: "check"},
			{ID: "e2", From: "check", To: "send", Input: []InputMapping{{Source: SourceFlow, Variable: "write.file", MapTo: "file"}}},
		},
	})
	require.NoError(t, err)
	file := map[string]pkgworkflow.ParameterSchema{"file": {Name: "file", Type: "string"}}
	require.NoError(t, graph.UpdateNodeMetadata("write", &packages.FunctionMetadata{Output: packages.FunctionOutputMetadata{Parameters: file}}))
	require.NoError(t, graph.UpdateNodeMetadata("check", &packages.FunctionMetadata{}))
	require.NoError(t, graph.UpdateNodeMetadata("send", &packages.FunctionMetadata{Input: packages.FunctionInputMetadata{Parameters: file}}))
	send, err := graph.FindNode("send")
	require.NoError(t, err)
	edge := send.InputEdges()[0]

	w := New(pkgworkflow.NewID(), graph, "default")
	w.aggregatedOutput.Set("write.file", "report.pdf")

	args, err := w.inputMapping(edge, edge.Input())
	require.NoError(t, err)
	require.Equal(t, map[string]any{"file": "report.pdf"}, args)
}
