//go:build e2e && e2e_multinode

package e2e

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestMultiNode_ConcurrencyLimitCountsAcrossNodes fills the limit of one customer on the first node.
// The second node must hold back the next run of that customer, but not a run of another one.
func TestMultiNode_ConcurrencyLimitCountsAcrossNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping multi-node e2e in short mode")
	}
	nodes := multiNodeURLs(t)
	client := NewHTTPClient()
	for _, n := range nodes {
		require.NoError(t, WaitForHealth(client, n), "node %s should be healthy", n)
	}
	first, second := nodes[0], nodes[1]

	schemaID := "e2e-shared-limit-" + uuid.New().String()
	schema, err := json.Marshal(map[string]any{
		"id":          schemaID,
		"name":        "Shared limit",
		"concurrency": map[string]any{"limit": 1, "key": "input.customerId"},
		"nodes": []map[string]any{
			{"id": "start", "function": "fuse/pkg/debug/nil"},
			{"id": "wait", "function": "system/wait"},
		},
		"edges": []map[string]any{{"id": "start-to-wait", "from": "start", "to": "wait"}},
	})
	require.NoError(t, err)
	code, err := PUTJSON(client, first+"/v1/schemas/"+schemaID, schema)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	trigger := func(node, customer string) string {
		body, marshalErr := json.Marshal(map[string]any{"schemaID": schemaID, "input": map[string]any{"customerId": customer}})
		require.NoError(t, marshalErr)
		status, respBody, postErr := POSTJSON(client, node+"/v1/workflows/trigger", body)
		require.NoError(t, postErr)
		require.Equal(t, http.StatusOK, status, "body=%s", string(respBody))
		var resp struct {
			WorkflowID string `json:"workflowId"`
		}
		require.NoError(t, json.Unmarshal(respBody, &resp))
		return resp.WorkflowID
	}
	cancel := func(node, id string) {
		_, _, cancelErr := POSTJSON(client, node+"/v1/workflows/"+id+"/cancel", []byte(`{"reason":"e2e"}`))
		require.NoError(t, cancelErr)
	}
	requireStatus := func(id, status, why string) {
		t.Helper()
		_, waitErr := WaitForWorkflowStatus(client, second, id, status, DefaultStatusTimeout)
		require.NoError(t, waitErr, why)
	}

	running := trigger(first, "a")
	requireStatus(running, "sleeping", "the first run starts")
	waiting := trigger(second, "a")
	cancelled := trigger(second, "a")
	other := trigger(second, "b")

	requireStatus(other, "sleeping", "another customer has its own limit")
	requireStatus(waiting, "untriggered", "the limit is full on the other node")
	requireStatus(cancelled, "untriggered", "the limit is full on the other node")
	cancel(first, cancelled)
	requireStatus(cancelled, "cancelled", "any node can cancel a run that waits")

	cancel(first, running)
	requireStatus(waiting, "sleeping", "the free slot goes to the run that waits")
	cancel(first, waiting)
	cancel(second, waiting)
	cancel(second, other)
}
