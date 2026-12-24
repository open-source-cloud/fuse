package workflow

import (
	"encoding/json"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

// inputErrorWorkflow runs start, then sum with the given mapping to one of its inputs: "count" (int),
// "values" ([]float64) or "name" (string). An error edge leads to "rescue".
func inputErrorWorkflow(t *testing.T, input InputMapping, withErrorEdge bool) *Workflow {
	t.Helper()
	schema := &GraphSchema{
		ID: "input-error", Name: "input error",
		Nodes: []*NodeSchema{
			{ID: "start", Function: "fn/start"},
			{ID: "sum", Function: "fn/sum", Retry: &RetryPolicy{MaxAttempts: 3, Backoff: BackoffConfig{Type: BackoffFixed}}},
			{ID: "rescue", Function: "fn/rescue"},
		},
		Edges: []*EdgeSchema{
			{ID: "e1", From: "start", To: "sum", Input: []InputMapping{input}},
			{ID: "e2", From: "sum", To: "rescue", OnError: withErrorEdge},
		},
	}
	graph, err := NewGraph(schema)
	require.NoError(t, err)
	require.NoError(t, graph.UpdateNodeMetadata("start", &packages.FunctionMetadata{}))
	require.NoError(t, graph.UpdateNodeMetadata("rescue", &packages.FunctionMetadata{}))
	require.NoError(t, graph.UpdateNodeMetadata("sum", &packages.FunctionMetadata{Input: packages.FunctionInputMetadata{
		Parameters: map[string]pkgworkflow.ParameterSchema{
			"count":  {Name: "count", Type: "int"},
			"values": {Name: "values", Type: "[]float64", Required: true},
			"name":   {Name: "name", Type: "string"},
		},
	}}))
	return New(pkgworkflow.NewID(), graph, "default")
}

// runToSum finishes the start node with the given output and returns the action for sum.
func runToSum(t *testing.T, w *Workflow, output map[string]any) *workflowactions.RunFunctionAction {
	t.Helper()
	start, ok := w.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	result := pkgworkflow.NewFunctionResultSuccessWith(output)
	w.SetResultFor(start.FunctionExecID, &result)
	action, ok := w.Next(start.ThreadID).(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	return action
}

func fromSchema(value any, to string) InputMapping {
	return InputMapping{Source: SourceSchema, Value: value, MapTo: to}
}

func fromStartOut(to string) InputMapping {
	return InputMapping{Source: SourceFlow, Variable: "start.out", MapTo: to}
}

func TestInputError_WrongTypeNamesTheNodeInputAndTypes(t *testing.T) {
	const prefix = `wrong input type: node "sum": input `
	tests := []struct {
		name   string
		input  InputMapping
		output any
		want   string
	}{
		{"schema text for a list", fromSchema("five", "values"), nil, prefix + `"values" expects []float64, got string`},
		{"schema text for a number", fromSchema("five", "count"), nil, prefix + `"count" expects int, got string`},
		{"flow text for a number", fromStartOut("count"), "five", prefix + `"count" expects int, got string`},
		{"flow text for a list", fromStartOut("values"), "five", prefix + `"values" expects []float64, got string`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := inputErrorWorkflow(t, tt.input, false)
			action := runToSum(t, w, map[string]any{"out": tt.output})
			require.Equal(t, tt.want, w.InputError(action.FunctionExecID))
		})
	}
}

func TestInputError_ConvertedAndMissingValuesAreNotErrors(t *testing.T) {
	tests := []struct {
		name   string
		input  InputMapping
		output map[string]any
		want   map[string]any
	}{
		{"JSON number for an int", fromStartOut("count"), map[string]any{"out": float64(5)}, map[string]any{"count": 5}},
		{"numeric text for an int", fromStartOut("count"), map[string]any{"out": "5"}, map[string]any{"count": 5}},
		{"number for a string", fromStartOut("name"), map[string]any{"out": 5}, map[string]any{"name": "5"}},
		{"one number for a list", fromStartOut("values"), map[string]any{"out": 5}, map[string]any{"values": []float64{5}}},
		{"missing number", fromStartOut("count"), nil, map[string]any{}},
		{"missing list", fromStartOut("values"), nil, map[string]any{}},
		{"null in the schema", fromSchema(nil, "values"), nil, map[string]any{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := inputErrorWorkflow(t, tt.input, false)
			action := runToSum(t, w, tt.output)
			require.Empty(t, w.InputError(action.FunctionExecID))
			require.Equal(t, tt.want, action.Args)
		})
	}
}

func TestHandleNodeFailure_InputErrorSkipsRetriesAndTakesTheErrorEdge(t *testing.T) {
	w := inputErrorWorkflow(t, fromSchema("five", "values"), true)
	action := runToSum(t, w, nil)
	failed := pkgworkflow.FunctionResult{Output: pkgworkflow.FunctionOutput{Status: pkgworkflow.FunctionError}}
	w.SetResultFor(action.FunctionExecID, &failed)

	next, ok := w.HandleNodeFailure(action.ThreadID, action.FunctionExecID).(*workflowactions.RunFunctionAction)

	require.True(t, ok, "the same input would fail again, so there is no retry")
	require.Equal(t, "fn/rescue", next.FunctionID)
}

func TestInputError_SurvivesResumeAndManualRetry(t *testing.T) {
	w := inputErrorWorkflow(t, fromSchema("five", "values"), false)
	action := runToSum(t, w, nil)
	want := w.InputError(action.FunctionExecID)

	stored, err := json.Marshal(w.Journal().Entries())
	require.NoError(t, err)
	var entries []JournalEntry
	require.NoError(t, json.Unmarshal(stored, &entries))
	resumed := New(w.ID(), w.Graph(), "default")
	resumed.Journal().LoadFrom(entries)

	pending, ok := resumed.Resume().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	require.Equal(t, action.FunctionExecID, pending.FunctionExecID)
	require.Equal(t, want, resumed.InputError(pending.FunctionExecID))

	failed := pkgworkflow.FunctionResult{Output: pkgworkflow.FunctionOutput{Status: pkgworkflow.FunctionError}}
	resumed.SetResultFor(pending.FunctionExecID, &failed)
	resumed.SetState(StateError)
	retry, err := resumed.RetryNode(pending.FunctionExecID)
	require.NoError(t, err)
	require.Equal(t, want, resumed.InputError(retry.(*workflowactions.RunFunctionAction).FunctionExecID))
}
