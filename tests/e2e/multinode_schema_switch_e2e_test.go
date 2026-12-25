//go:build e2e && e2e_multinode

package e2e

// One replica gets the request that turns a workflow off, on or deletes it. The others are never told,
// and must obey too.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func switchCall(t *testing.T, client *http.Client, method, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	require.NoError(t, err)
	res, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, string(body)
}

// runsOf returns how many executions a schema has.
func runsOf(t *testing.T, client *http.Client, url, schemaID string) int {
	t.Helper()
	code, body := switchCall(t, client, http.MethodGet, fmt.Sprintf("%s/v1/workflows?schemaId=%s", url, schemaID))
	require.Equal(t, http.StatusOK, code, body)
	var list struct {
		Total int `json:"total"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	return list.Total
}

// everySecond saves a workflow that starts each second.
func everySecond(t *testing.T, client *http.Client, url string) string {
	t.Helper()
	id := "switch-cron-" + uuid.NewString()[:8]
	putJSON(t, client, fmt.Sprintf("%s/v1/schemas/%s", url, id), map[string]any{
		"id": id, "name": id,
		"nodes": []any{replicaNode("start", "fuse/pkg/debug/nil"), replicaNode("end", "fuse/pkg/debug/nil")},
		"edges": []any{replicaEdge("start", "end")},
		"triggerConfig": map[string]any{
			"type": "cron", "cron": map[string]any{"expression": "@every 1s", "catchUp": "all"},
		},
	})
	return id
}

func TestMultiNode_WorkflowTurnedOffStopsOnEveryNode(t *testing.T) {
	t.Parallel()
	client, nodes := healthyNodes(t)
	for name, request := range map[string]func(id string) (method, path string){
		"turned off": func(id string) (string, string) { return http.MethodPost, "/v1/schemas/" + id + "/disable" },
		"deleted":    func(id string) (string, string) { return http.MethodDelete, "/v1/schemas/" + id },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			id := everySecond(t, client, nodes[0])
			require.Eventually(t, func() bool { return runsOf(t, client, nodes[0], id) >= 5 }, 45*time.Second, 500*time.Millisecond)
			// Give every replica the time to read the schedule.
			time.Sleep(31 * time.Second)

			method, path := request(id)
			code, body := switchCall(t, client, method, nodes[0]+path)
			require.Equal(t, http.StatusOK, code, body)
			time.Sleep(2 * time.Second) // runs that were accepted in the same instant
			before := runsOf(t, client, nodes[0], id)
			for _, node := range nodes {
				code, body, err := POSTJSON(client, node+"/v1/workflows/trigger", []byte(`{"schemaID":"`+id+`"}`))
				require.NoError(t, err)
				require.Contains(t, []int{http.StatusConflict, http.StatusNotFound}, code, "%s: %s", node, body)
			}
			time.Sleep(8 * time.Second)
			require.Equal(t, before, runsOf(t, client, nodes[0], id), "a replica still starts it")
		})
	}
}

func TestMultiNode_WorkflowTurnedOnAgainRunsNothingItMissed(t *testing.T) {
	t.Parallel()
	client, nodes := healthyNodes(t)
	id := everySecond(t, client, nodes[0])
	require.Eventually(t, func() bool { return runsOf(t, client, nodes[0], id) >= 2 }, 45*time.Second, 500*time.Millisecond)
	code, body := switchCall(t, client, http.MethodPost, nodes[0]+"/v1/schemas/"+id+"/disable")
	require.Equal(t, http.StatusOK, code, body)
	time.Sleep(2 * time.Second)
	before := runsOf(t, client, nodes[0], id)
	off := 20 * time.Second
	time.Sleep(off)

	code, body = switchCall(t, client, http.MethodPost, nodes[1]+"/v1/schemas/"+id+"/enable")
	require.Equal(t, http.StatusOK, code, body)
	require.Eventually(t, func() bool { return runsOf(t, client, nodes[1], id) > before }, replicaBudget, 250*time.Millisecond)

	require.Less(t, runsOf(t, client, nodes[1], id)-before, int(off/time.Second), "it made up for the time it was off")
	code, _ = switchCall(t, client, http.MethodDelete, nodes[0]+"/v1/schemas/"+id)
	require.Equal(t, http.StatusOK, code)
}

func TestMultiNode_WaitingExecutionGoesOnAfterItsWorkflowIsDeleted(t *testing.T) {
	t.Parallel()
	client, nodes := healthyNodes(t)
	owner, other := nodes[0], nodes[1]
	id := "switch-sleep-" + uuid.NewString()[:8]
	putSchema(t, client, owner, id,
		[]map[string]any{replicaNode("start", "fuse/pkg/debug/nil"), replicaNode("sleep", "system/sleep"), replicaNode("end", "fuse/pkg/debug/nil")},
		[]map[string]any{replicaEdge("start", "sleep", constant("8s", "duration")), replicaEdge("sleep", "end")})
	wfID := TriggerExampleWorkflow(t, client, owner, id)
	_, err := WaitForWorkflowStatus(client, owner, wfID, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err)

	code, body := switchCall(t, client, http.MethodDelete, other+"/v1/schemas/"+id)
	require.Equal(t, http.StatusOK, code, body)

	resp, err := WaitForWorkflowTerminal(client, other, wfID, 45*time.Second)
	require.NoError(t, err)
	require.Equal(t, "finished", resp.Status)

	replayed, raw, err := POSTJSON(client, other+"/v1/workflows/"+wfID+"/replay", []byte(`{}`))
	require.NoError(t, err)
	require.Equal(t, http.StatusAccepted, replayed, string(raw))
	var replay struct {
		WorkflowID string `json:"workflowId"`
	}
	require.NoError(t, json.Unmarshal(raw, &replay))
	resp, err = WaitForWorkflowTerminal(client, owner, replay.WorkflowID, 45*time.Second)
	require.NoError(t, err)
	require.Equal(t, "finished", resp.Status)
}
