//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// TestE2E_SDK_SchemaTriggerAndWait drives a full run through the Go SDK: upsert a schema,
// trigger it, wait for it to finish and read its trace and snapshot.
func TestE2E_SDK_SchemaTriggerAndWait(t *testing.T) {
	t.Parallel()
	hc, base := RequireE2E(t)
	c, err := fuse.NewClient(base, fuse.WithHTTPClient(hc))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), DefaultStatusTimeout)
	defer cancel()

	// Arrange
	schema := fuse.Schema{
		ID:   "sdk-e2e-sum",
		Name: "SDK e2e sum",
		Nodes: []fuse.Node{
			{ID: "trigger", Function: "fuse/pkg/debug/nil"},
			{ID: "rand", Function: "fuse/pkg/logic/rand"},
			{ID: "sum", Function: "fuse/pkg/logic/sum"},
		},
		Edges: []fuse.Edge{
			{ID: "e1", From: "trigger", To: "rand", Input: []fuse.InputMapping{
				{Source: fuse.SourceSchema, Value: 1, MapTo: "min"},
				{Source: fuse.SourceSchema, Value: 10, MapTo: "max"},
			}},
			{ID: "e2", From: "rand", To: "sum", Input: []fuse.InputMapping{
				{Source: fuse.SourceFlow, Variable: "rand.rand", MapTo: "values"},
			}},
		},
	}
	_, err = c.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)

	// Act
	run, err := c.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
	require.NoError(t, err)
	status, err := c.WaitForWorkflow(ctx, run.WorkflowID, StatusPollInterval)

	// Assert
	require.NoError(t, err)
	assert.Equal(t, fuse.StateFinished, status.Status)

	stored, err := c.GetSchema(ctx, schema.ID)
	require.NoError(t, err)
	assert.Equal(t, schema.Name, stored.Name)
	assert.Len(t, stored.Nodes, 3)

	trace, err := c.GetWorkflowTrace(ctx, run.WorkflowID)
	require.NoError(t, err)
	assert.Equal(t, run.WorkflowID, trace.WorkflowID)
	assert.NotEmpty(t, trace.Steps)

	snap, err := c.GetWorkflowSnapshot(ctx, run.WorkflowID)
	require.NoError(t, err)
	assert.Equal(t, run.WorkflowID, snap.WorkflowID)

	list, err := c.ListExecutions(ctx, schema.ID, fuse.ListExecutionsOptions{Size: 10})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, list.Total, 1)
}

func TestE2E_SDK_NotFoundIsAPIError(t *testing.T) {
	t.Parallel()
	hc, base := RequireE2E(t)
	c, err := fuse.NewClient(base, fuse.WithHTTPClient(hc))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Act
	_, err = c.GetWorkflow(ctx, "00000000-0000-0000-0000-000000000000")

	// Assert
	assert.True(t, fuse.IsNotFound(err), "err=%v", err)
}
