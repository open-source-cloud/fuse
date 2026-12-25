//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

func TestE2E_undo_lastStepFirstWhenAStepFails(t *testing.T) {
	t.Parallel()
	c := featureClient(t)
	ctx := context.Background()
	undo := func(value string) *fuse.Undo {
		return &fuse.Undo{Function: fnSum, Input: []fuse.InputMapping{{Source: "flow", Variable: value, MapTo: "values"}}}
	}
	schema := chain("undo-steps",
		step{"first", fnSum, inputs{"values": []any{1, 2}}},
		step{"second", fnSum, inputs{"values": []any{3, 4}}},
		step{"broken", "fuse/pkg/debug/fail", inputs{"failCount": 9, "message": "no luck"}},
	)
	schema.Nodes[1].Undo, schema.Nodes[2].Undo = undo("first.sum"), undo("second.sum")
	_, err := c.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)

	source := trigger(t, c, schema.ID)
	trace := finish(t, c, source, "error")

	undone := map[string]*fuse.StepUndo{}
	for _, s := range trace.Steps {
		undone[s.FunctionNodeID] = s.Undo
	}
	require.NotNil(t, undone["first"])
	require.NotNil(t, undone["second"])
	assert.Nil(t, undone["broken"])
	assert.Equal(t, "undone", undone["first"].Status)
	assert.Equal(t, "undone", undone["second"].Status)
	assert.InDelta(t, 3, undone["first"].Output.Data["sum"], 0, "it read the output of its step")
	assert.False(t, undone["first"].StartedAt.Before(*undone["second"].CompletedAt), "the last step is undone first")

	_, err = c.RetryWorkflow(ctx, source, fuse.RetryWorkflowRequest{})
	var apiErr *fuse.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusConflict, apiErr.StatusCode)
	plan, err := c.ReplayWorkflow(ctx, source, fuse.ReplayWorkflowRequest{ReplayOptions: fuse.ReplayOptions{FromFailed: true}, DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"first"}, plan.Start)
}
