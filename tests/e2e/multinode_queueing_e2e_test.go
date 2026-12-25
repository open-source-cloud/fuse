//go:build e2e && e2e_multinode

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func triggerWith(t *testing.T, client *http.Client, node, schemaID string, input map[string]any) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"schemaID": schemaID, "input": input})
	require.NoError(t, err)
	code, answer, err := POSTJSON(client, node+"/v1/workflows/trigger", body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, "body=%s", answer)
	var started struct {
		WorkflowID string `json:"workflowId"`
	}
	require.NoError(t, json.Unmarshal(answer, &started))
	return started.WorkflowID
}

func joinedInto(t *testing.T, client *http.Client, node, workflowID string) string {
	t.Helper()
	code, answer, err := GET(client, node+"/v1/workflows/"+workflowID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code)
	var workflow struct {
		JoinedInto string `json:"joinedInto"`
	}
	require.NoError(t, json.Unmarshal(answer, &workflow))
	return workflow.JoinedInto
}

// TestMultiNode_DebounceJoinsEventsOfAllNodes sends the events of one order to different nodes. Only
// the latest runs, and the event of another order is not touched.
func TestMultiNode_DebounceJoinsEventsOfAllNodes(t *testing.T) {
	client, nodes := healthyNodes(t)
	schemaID := "e2e-debounce-" + uuid.NewString()
	putJSON(t, client, nodes[0]+"/v1/schemas/"+schemaID, map[string]any{
		"id": schemaID, "name": schemaID,
		"debounce": map[string]any{"key": "input.orderId", "wait": "2s"},
		"nodes":    []map[string]any{replicaNode("start", "fuse/pkg/debug/nil"), replicaNode("end", "fuse/pkg/debug/nil")},
		"edges":    []map[string]any{replicaEdge("start", "end")},
	})

	order := make([]string, 0, 6)
	for i := range cap(order) {
		order = append(order, triggerWith(t, client, nodes[i%len(nodes)], schemaID, map[string]any{"orderId": "a", "version": i}))
	}
	other := triggerWith(t, client, nodes[1], schemaID, map[string]any{"orderId": "b"})

	latest := order[len(order)-1]
	for _, id := range []string{latest, other} {
		_, err := WaitForWorkflowStatus(client, nodes[0], id, "finished", replicaBudget)
		require.NoError(t, err)
		require.Empty(t, joinedInto(t, client, nodes[0], id))
	}
	for i, id := range order[:len(order)-1] {
		_, err := WaitForWorkflowStatus(client, nodes[1], id, "cancelled", replicaBudget)
		require.NoError(t, err, "event %d", i)
		require.Equal(t, latest, joinedInto(t, client, nodes[1], id), "event %d", i)
	}
}

// TestMultiNode_PriorityDecidesWhoStartsFirst fills the limit and queues runs on different nodes.
// The one with the highest priority gets the free slot, although it came last.
func TestMultiNode_PriorityDecidesWhoStartsFirst(t *testing.T) {
	client, nodes := healthyNodes(t)
	schemaID := "e2e-priority-" + uuid.NewString()
	putJSON(t, client, nodes[0]+"/v1/schemas/"+schemaID, map[string]any{
		"id": schemaID, "name": schemaID,
		"concurrency": map[string]any{"limit": 1, "priority": `input.plan == "paid" ? 10 : 0`},
		"nodes":       []map[string]any{replicaNode("start", "fuse/pkg/debug/nil"), replicaNode("wait", "system/wait")},
		"edges":       []map[string]any{replicaEdge("start", "wait")},
	})
	cancel := func(id string) {
		_, _, err := POSTJSON(client, fmt.Sprintf("%s/v1/workflows/%s/cancel", nodes[0], id), []byte(`{"reason":"e2e"}`))
		require.NoError(t, err)
	}
	waitFor := func(id, status string) {
		t.Helper()
		_, err := WaitForWorkflowStatus(client, nodes[0], id, status, replicaBudget)
		require.NoError(t, err)
	}

	running := triggerWith(t, client, nodes[0], schemaID, map[string]any{"plan": "free"})
	waitFor(running, "sleeping")
	free := triggerWith(t, client, nodes[0], schemaID, map[string]any{"plan": "free"})
	waitFor(free, "untriggered")
	paid := triggerWith(t, client, nodes[1], schemaID, map[string]any{"plan": "paid"})
	waitFor(paid, "untriggered")

	cancel(running)
	waitFor(paid, "sleeping")
	waitFor(free, "untriggered")
	cancel(paid)
	waitFor(free, "sleeping")
	cancel(free)
}
