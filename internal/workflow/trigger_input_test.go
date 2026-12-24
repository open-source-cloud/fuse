package workflow

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const triggerInputSchema = `{
  "id": "trigger-input",
  "name": "Trigger input",
  "nodes": [
    {"id": "start", "function": "fuse/pkg/debug/nil"},
    {"id": "next", "function": "fuse/pkg/debug/print"}
  ],
  "edges": [
    {"id": "e1", "from": "start", "to": "next", "input": [
      {"source": "flow", "variable": "start.orderId", "mapTo": "orderId"},
      {"source": "flow", "variable": "start.customer.name", "mapTo": "customer"}
    ]}
  ]
}`

func newTriggerInputWorkflow(t *testing.T) (*Workflow, *Graph) {
	t.Helper()
	schema, err := NewGraphSchemaFromJSON([]byte(triggerInputSchema))
	require.NoError(t, err)
	g, err := NewGraph(schema)
	require.NoError(t, err)

	start, err := g.FindNode("start")
	require.NoError(t, err)
	start.functionMetadata = &packages.FunctionMetadata{}
	next, err := g.FindNode("next")
	require.NoError(t, err)
	next.functionMetadata = &packages.FunctionMetadata{Input: packages.FunctionInputMetadata{
		Parameters: map[string]pkgwf.ParameterSchema{
			"orderId":  {Name: "orderId", Type: "string"},
			"customer": {Name: "customer", Type: "string"},
		},
	}}
	return New(pkgwf.ID("wf-trigger-input"), g, "default"), g
}

func TestWorkflowTrigger_PassesInputToTriggerNode(t *testing.T) {
	w, _ := newTriggerInputWorkflow(t)
	w.SetTriggerInput(map[string]any{"orderId": "42"})

	act := w.Trigger()

	run, ok := act.(*workflowactions.RunFunctionAction)
	require.True(t, ok, "got %T", act)
	assert.Equal(t, "42", run.Args["orderId"])
	var started *JournalEntry
	for _, e := range w.Journal().Entries() {
		if e.Type == JournalStepStarted {
			started = &e
		}
	}
	require.NotNil(t, started)
	assert.Equal(t, "42", started.Input["orderId"], "trigger input must be journaled for replay")
}

func TestWorkflowTrigger_InputIsReadableDownstream(t *testing.T) {
	w, g := newTriggerInputWorkflow(t)
	w.SetTriggerInput(map[string]any{
		"orderId":  "42",
		"customer": map[string]any{"name": "Ana"},
	})
	run, ok := w.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)

	result := pkgwf.NewFunctionResultSuccess()
	w.SetResultFor(run.FunctionExecID, &result)

	start, err := g.FindNode("start")
	require.NoError(t, err)
	edge := start.OutputEdges()[0]
	args, err := w.inputMapping(edge, edge.Input())
	require.NoError(t, err)

	assert.Equal(t, "42", args["orderId"])
	assert.Equal(t, "Ana", args["customer"])
}

func TestWorkflowTrigger_NoInputKeepsEmptyArgs(t *testing.T) {
	w, _ := newTriggerInputWorkflow(t)

	run, ok := w.Trigger().(*workflowactions.RunFunctionAction)

	require.True(t, ok)
	assert.Empty(t, run.Args)
}
