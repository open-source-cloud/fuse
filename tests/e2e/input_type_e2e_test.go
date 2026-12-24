//go:build e2e

package e2e

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// runInputType sends text to a function that adds numbers and returns the final status and the steps.
func runInputType(t *testing.T, schema fuse.Schema) (string, map[string]fuse.TraceStep) {
	t.Helper()
	c := featureClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err := c.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)
	started, err := c.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
	require.NoError(t, err)
	hc, base := RequireE2E(t)
	final, err := WaitForWorkflowTerminal(hc, base, started.WorkflowID, timeout)
	require.NoError(t, err)
	trace, err := c.GetWorkflowTrace(ctx, started.WorkflowID)
	require.NoError(t, err)
	steps := map[string]fuse.TraceStep{}
	for _, s := range trace.Steps {
		steps[s.FunctionNodeID] = s
	}
	return final.Status, steps
}

func TestInputOfTheWrongType_FailsTheNode(t *testing.T) {
	status, steps := runInputType(t, chain("input-type", step{"total", fnSum, inputs{"values": "five"}}))

	require.Equal(t, "error", status)
	require.NotNil(t, steps["total"].Error)
	require.Contains(t, *steps["total"].Error, `node "total": input "values" expects []float64, got string`)
}

func TestInputOfTheWrongType_IsCaughtByAnErrorEdge(t *testing.T) {
	schema := chain("input-type-edge", step{"total", fnSum, inputs{"values": "five"}})
	schema.Nodes = append(schema.Nodes, fuse.Node{ID: "rescue", Function: fnNil})
	rescue := edge("total", "rescue", nil)
	rescue.OnError = true
	schema.Edges = append(schema.Edges, rescue)

	status, steps := runInputType(t, schema)

	require.Equal(t, finished, status)
	require.Contains(t, steps, "rescue")
}
