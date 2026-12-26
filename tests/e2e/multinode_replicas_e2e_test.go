//go:build e2e && e2e_multinode

package e2e

// Replicas behind a load balancer: a request reaches any of them, and they may have no network
// between them. What one replica accepts must hold on all of them.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

const replicaBudget = 20 * time.Second

func healthyNodes(t *testing.T) (*http.Client, []string) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping multi-node e2e in short mode")
	}
	nodes := multiNodeURLs(t)
	client := NewHTTPClient()
	for _, n := range nodes {
		require.NoError(t, WaitForHealth(client, n), "node %s should be healthy", n)
	}
	return client, nodes
}

func putJSON(t *testing.T, client *http.Client, url string, body any) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	code, err := PUTJSON(client, url, raw)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, "PUT %s", url)
}

func replicaNode(id, function string) map[string]any {
	return map[string]any{"id": id, "function": function}
}

func replicaEdge(from, to string, input ...map[string]any) map[string]any {
	return map[string]any{"id": from + "-" + to, "from": from, "to": to, "input": input}
}

func constant(value any, mapTo string) map[string]any {
	return map[string]any{"source": "schema", "value": value, "mapTo": mapTo}
}

func putSchema(t *testing.T, client *http.Client, url, id string, nodes, edges []map[string]any) {
	t.Helper()
	putJSON(t, client, fmt.Sprintf("%s/v1/schemas/%s", url, id),
		map[string]any{"id": id, "name": id, "nodes": nodes, "edges": edges})
}

// waitingSchema saves a workflow that waits for an event right after its start.
func waitingSchema(t *testing.T, client *http.Client, url string) string {
	t.Helper()
	id := "replicas-wait-" + uuid.NewString()[:8]
	putSchema(t, client, url, id,
		[]map[string]any{replicaNode("start", "fuse/pkg/debug/nil"), replicaNode("wait", "system/wait"), replicaNode("end", "fuse/pkg/debug/nil")},
		[]map[string]any{replicaEdge("start", "wait", constant("24h", "timeout")), replicaEdge("wait", "end")})
	return id
}

func TestMultiNode_CancelOnNonOwnerNode(t *testing.T) {
	client, nodes := healthyNodes(t)
	owner, other := nodes[0], nodes[1]
	wfID := TriggerExampleWorkflow(t, client, owner, waitingSchema(t, client, owner))
	_, err := WaitForWorkflowStatus(client, owner, wfID, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err)

	code, body, err := POSTJSON(client, fmt.Sprintf("%s/v1/workflows/%s/cancel", other, wfID), []byte(`{}`))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, string(body))

	resp, err := WaitForWorkflowTerminal(client, other, wfID, replicaBudget)
	require.NoError(t, err, "still %q after a cancel through another node", statusOf(resp))
	require.Equal(t, "cancelled", resp.Status)
}

func TestMultiNode_PackageSavedOnOneNodeWorksOnTheOthers(t *testing.T) {
	client, nodes := healthyNodes(t)
	pkgID := "replicas-" + uuid.NewString()[:8]
	savePackage := func(url string, functions ...string) {
		fns := make([]map[string]any, 0, len(functions))
		for _, fn := range functions {
			fns = append(fns, map[string]any{"id": fn, "metadata": map[string]any{
				"transport": "http", "input": map[string]any{"customParameters": true, "parameters": []any{}},
				"output": map[string]any{"parameters": []any{}},
			}})
		}
		putJSON(t, client, fmt.Sprintf("%s/v1/packages/%s", url, pkgID),
			map[string]any{"id": pkgID, "endpoint": "http://localhost:1", "functions": fns})
	}
	uses := func(url, function string) int {
		id := "replicas-pkg-" + uuid.NewString()[:8]
		raw, err := json.Marshal(map[string]any{"id": id, "name": id,
			"nodes": []any{replicaNode("start", "fuse/pkg/debug/nil"), replicaNode("call", pkgID+"/"+function)},
			"edges": []any{replicaEdge("start", "call")}})
		require.NoError(t, err)
		code, err := PUTJSON(client, fmt.Sprintf("%s/v1/schemas/%s", url, id), raw)
		require.NoError(t, err)
		return code
	}

	savePackage(nodes[0], "one")
	deletePackageAfter(t, sdkClient(t, client, nodes[0]), pkgID)
	require.Equal(t, http.StatusOK, uses(nodes[1], "one"), "the other node does not know the new package")

	savePackage(nodes[0], "one", "two")
	require.Eventually(t, func() bool { return uses(nodes[1], "two") == http.StatusOK }, replicaBudget, 500*time.Millisecond,
		"the other node keeps the old version of the package")
}

func TestMultiNode_PackageDeletedOnOneNodeIsGoneOnTheOthers(t *testing.T) {
	// Arrange: both nodes have used the package
	client, nodes := healthyNodes(t)
	c := sdkClient(t, client, nodes[0])
	pkgID := "replicas-" + uuid.NewString()[:8]
	_, err := c.RegisterPackage(t.Context(), pkgID, fuse.Package{ID: pkgID, Functions: []fuse.Function{{
		ID: "one", Metadata: fuse.FunctionMetadata{Transport: fuse.TransportPull},
	}}})
	require.NoError(t, err)
	schema := fuse.Schema{
		ID: pkgID, Name: pkgID,
		Nodes: []fuse.Node{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "call", Function: pkgID + "/one"}},
		Edges: []fuse.Edge{{ID: "e", From: "start", To: "call"}},
	}
	for _, url := range nodes {
		_, err = sdkClient(t, client, url).UpsertSchema(t.Context(), pkgID, schema)
		require.NoError(t, err)
	}
	_, err = c.DeletePackage(t.Context(), pkgID)
	require.Error(t, err, "a workflow uses it")

	// Act
	_, err = c.DeleteSchema(t.Context(), pkgID, false)
	require.NoError(t, err)
	_, err = c.DeletePackage(t.Context(), pkgID)
	require.NoError(t, err)

	// Assert
	other := sdkClient(t, client, nodes[1])
	require.Eventually(t, func() bool {
		_, err := other.UpsertSchema(t.Context(), pkgID, schema)
		if err == nil {
			_, _ = other.DeleteSchema(t.Context(), pkgID, true)
		}
		return err != nil
	}, replicaBudget, 500*time.Millisecond, "the other node still has the deleted package")
}

func TestMultiNode_SavingASchemaMakesOneVersion(t *testing.T) {
	client, nodes := healthyNodes(t)
	id := waitingSchema(t, client, nodes[0])
	time.Sleep(3 * time.Second) // time for a peer to apply the change a second time

	code, body, err := GET(client, fmt.Sprintf("%s/v1/schemas/%s/versions", nodes[1], id))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, string(body))
	var got struct {
		LatestVersion int `json:"latestVersion"`
	}
	require.NoError(t, json.Unmarshal(body, &got), string(body))
	require.Equal(t, 1, got.LatestVersion, "one save made several versions: %s", body)
}

func TestMultiNode_RetryOnNonOwnerNode(t *testing.T) {
	client, nodes := healthyNodes(t)
	owner, other := nodes[0], nodes[1]
	id := "replicas-retry-" + uuid.NewString()[:8]
	putSchema(t, client, owner, id,
		[]map[string]any{replicaNode("start", "fuse/pkg/debug/nil"), replicaNode("call", "fuse/pkg/debug/fail")},
		[]map[string]any{replicaEdge("start", "call", constant(99, "failCount"))})
	wfID := TriggerExampleWorkflow(t, client, owner, id)
	_, err := WaitForWorkflowStatus(client, owner, wfID, "error", DefaultStatusTimeout)
	require.NoError(t, err)
	require.Equal(t, 1, failedSteps(t, client, other, wfID))

	code, body, err := POSTJSON(client, fmt.Sprintf("%s/v1/workflows/%s/retry", other, wfID), []byte(`{"strategy":"from-failed"}`))
	require.NoError(t, err)
	require.Equal(t, http.StatusAccepted, code, string(body))
	require.Eventually(t, func() bool { return failedSteps(t, client, other, wfID) == 2 }, replicaBudget, 500*time.Millisecond,
		"the retry accepted by another node never ran")
}

func failedSteps(t *testing.T, client *http.Client, url, wfID string) int {
	t.Helper()
	code, body, err := GET(client, fmt.Sprintf("%s/v1/workflows/%s/trace", url, wfID))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, string(body))
	var trace struct {
		Steps []struct {
			Status string `json:"status"`
		} `json:"steps"`
	}
	require.NoError(t, json.Unmarshal(body, &trace))
	failed := 0
	for _, step := range trace.Steps {
		if step.Status == "failed" {
			failed++
		}
	}
	return failed
}
