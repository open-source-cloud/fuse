//go:build e2e && e2e_multinode

package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// TestMultiNode_ResultReadOnAnotherNode waits for a workflow on a node that does not run it, and
// answers the event it waits for on that node.
func TestMultiNode_ResultReadOnAnotherNode(t *testing.T) {
	// Arrange
	nodes := multiNodeURLs(t)
	hc := NewHTTPClient()
	clients := make([]*fuse.Client, len(nodes))
	for i, node := range nodes {
		require.NoError(t, WaitForHealth(hc, node))
		c, err := fuse.NewClient(node, fuse.WithHTTPClient(hc))
		require.NoError(t, err)
		clients[i] = c
	}
	schema := chain("multinode-result", step{"ask", "system/wait", nil}, step{"answer", fnRespond, inputs{"status": 201, "body": from("ask.data.color")}})
	schema.TriggerConfig = &fuse.TriggerConfig{Type: "webhook", Webhook: &fuse.WebhookTrigger{
		Path: "/multinode-result", Auth: &fuse.WebhookAuth{Type: fuse.WebhookAuthNone}, Reply: &fuse.WebhookReply{Wait: "10s"},
	}}
	_, err := clients[0].UpsertSchema(t.Context(), schema.ID, schema)
	require.NoError(t, err)

	for i := range nodes {
		owner, other := i, (i+1)%len(nodes)

		// Act: a workflow that waits for an event is answered with a 202
		start := time.Now()
		accepted := callHook(t, nodes[owner], http.MethodPost, "/multinode-result", `{}`, "Content-Type", "application/json")
		require.Equal(t, http.StatusAccepted, accepted.status, accepted.body)
		assert.Less(t, time.Since(start), 5*time.Second)
		var pending fuse.WorkflowResult
		require.NoError(t, json.Unmarshal([]byte(accepted.body), &pending))

		awakeableID, err := PendingAwakeableID(hc, nodes[other], pending.WorkflowID)
		require.NoError(t, err)
		_, err = clients[other].ResolveAwakeable(t.Context(), awakeableID, map[string]any{"color": "green"})
		require.NoError(t, err)

		// Assert
		require.Eventually(t, func() bool {
			result, err := clients[other].GetWorkflowResult(t.Context(), pending.WorkflowID, 5*time.Second)
			return err == nil && result.Output == "green"
		}, DefaultStatusTimeout, 100*time.Millisecond)
	}
}
