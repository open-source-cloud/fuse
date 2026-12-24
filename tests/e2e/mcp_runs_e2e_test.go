//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

func mcpSession(ctx context.Context, t *testing.T) *mcp.ClientSession {
	t.Helper()
	hc, base := RequireE2E(t)
	client := mcp.NewClient(&mcp.Implementation{Name: "fuse-e2e", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: base + "/mcp", HTTPClient: hc}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// callTool runs a tool and decodes its JSON answer into out.
func callTool(ctx context.Context, t *testing.T, session *mcp.ClientSession, name string, args map[string]any, out any) {
	t.Helper()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.False(t, res.IsError, toJSON(t, res.Content))
	require.Len(t, res.Content, 1)
	text, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.NoError(t, json.Unmarshal([]byte(text.Text), out))
}

func TestE2E_mcp_findsAFailedRunAndRetriesIt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	hc, base := RequireE2E(t)
	c := featureClient(t)
	session := mcpSession(ctx, t)
	suffix := uuid.NewString()[:8]
	key := "e2e/mcp/" + suffix + ".pdf"

	// Arrange: a run that fails because its file does not exist yet
	schema := chain("mcp-retry-"+suffix, step{"info", "fuse/pkg/pdf/info", inputs{"file": key}})
	_, err := c.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)
	started, err := c.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
	require.NoError(t, err)
	failed, err := WaitForWorkflowTerminal(hc, base, started.WorkflowID, timeout)
	require.NoError(t, err)
	require.Equal(t, fuse.StateError, failed.Status)

	// Act: find it, fix the cause and retry
	var runs fuse.ExecutionList
	callTool(ctx, t, session, "list_workflows", map[string]any{"schemaId": schema.ID, "status": "error"}, &runs)
	require.Len(t, runs.Items, 1)
	assert.Equal(t, started.WorkflowID, runs.Items[0].WorkflowID)

	run(t, chain("mcp-file-"+suffix, step{"pdf", "fuse/pkg/document/to-pdf", inputs{"markdown": "# Fixed", "output": key}}))
	var retried fuse.RetryWorkflowResponse
	callTool(ctx, t, session, "retry_workflow", map[string]any{"workflowId": started.WorkflowID}, &retried)

	// Assert
	assert.Equal(t, started.WorkflowID, retried.OriginalWorkflowID)
	// The run stays in error until the engine has loaded it again, so a terminal state is no answer yet.
	require.Eventually(t, func() bool {
		resp, getErr := c.GetWorkflow(ctx, started.WorkflowID)
		return getErr == nil && resp.Status == finished
	}, DefaultStatusTimeout, StatusPollInterval)
	callTool(ctx, t, session, "list_workflows", map[string]any{"schemaId": schema.ID, "status": "error"}, &runs)
	assert.Zero(t, runs.Total)
}

func TestE2E_mcp_cancelsAWaitingRun(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	hc, base := RequireE2E(t)
	session := mcpSession(ctx, t)
	id := UpsertAndTriggerExampleWorkflow(t, hc, base, WorkflowsDirForTests(t), "awakeable-test")
	_, err := WaitForWorkflowStatus(hc, base, id, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err)

	var cancelled fuse.CancelWorkflowResponse
	callTool(ctx, t, session, "cancel_workflow", map[string]any{"workflowId": id, "reason": "e2e"}, &cancelled)

	assert.Equal(t, id, cancelled.WorkflowID)
	_, err = WaitForWorkflowStatus(hc, base, id, "cancelled", DefaultStatusTimeout)
	require.NoError(t, err)
}
