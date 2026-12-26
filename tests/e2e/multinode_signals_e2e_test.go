//go:build e2e && e2e_multinode

package e2e

// Multi-node signal delivery tests.
//
// Behind a load balancer, the request that resolves an awakeable (or delivers an async
// function result) can land on a replica that does not run the workflow. The signal must
// still reach the workflow: it is stored in workflow_signals and delivered by the replica
// that runs it (#103).
//
// They need a stack with each node on its own port, so they sit behind their own build tag.
//
// Run against the 3-node e2e stack (each node exposed on its own port):
//
//	docker compose --profile e2e up -d --wait
//	go test -tags="e2e e2e_multinode" ./tests/e2e -run TestMultiNode -v -count=1
//
// Override the node URLs with E2E_NODE_URLS (comma separated, at least two).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	defaultNodeURLs     = "http://localhost:9091,http://localhost:9092,http://localhost:9093"
	awakeableSchemaID   = "awakeable-test"
	signalResolveBudget = 30 * time.Second
)

func multiNodeURLs(t *testing.T) []string {
	t.Helper()
	raw := os.Getenv("E2E_NODE_URLS")
	if raw == "" {
		raw = defaultNodeURLs
	}
	var urls []string
	for _, u := range strings.Split(raw, ",") {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			urls = append(urls, u)
		}
	}
	require.GreaterOrEqual(t, len(urls), 2, "E2E_NODE_URLS needs at least two nodes")
	return urls
}

// TestMultiNode_AwakeableResolvedOnNonOwnerNode triggers a waiting workflow on the first
// node and resolves its awakeable through a different node, as a load balancer would.
// The workflow must finish regardless of which replica received the resolve request.
func TestMultiNode_AwakeableResolvedOnNonOwnerNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping multi-node e2e in short mode")
	}
	nodes := multiNodeURLs(t)
	client := NewHTTPClient()
	for _, n := range nodes {
		require.NoError(t, WaitForHealth(client, n), "node %s should be healthy", n)
	}
	owner, other := nodes[0], nodes[1]

	UpsertSchema(t, client, owner, WorkflowsDirForTests(t), awakeableSchemaID)
	wfID := TriggerExampleWorkflow(t, client, owner, awakeableSchemaID)

	_, err := WaitForWorkflowStatus(client, owner, wfID, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err, "workflow should wait for the awakeable")

	awakeableID, err := PendingAwakeableID(client, other, wfID)
	require.NoError(t, err)

	body, err := json.Marshal(map[string]any{"data": map[string]any{"approved": true}})
	require.NoError(t, err)
	code, respBody, err := POSTJSON(client, fmt.Sprintf("%s/v1/awakeables/%s/resolve", other, awakeableID), body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code, "resolve on non-owner node: %s", string(respBody))

	resp, err := WaitForWorkflowTerminal(client, owner, wfID, signalResolveBudget)
	require.NoError(t, err,
		"workflow resolved via %s (owner %s) never left %q: the resolve signal was dropped on the non-owner node",
		other, owner, statusOf(resp))
	require.Equal(t, "finished", resp.Status)
}

// TestMultiNode_AnswerByKeyOnNonOwnerNode has a workflow wait for a phone number on the first node, and a
// second workflow bring the message of that number on another one.
func TestMultiNode_AnswerByKeyOnNonOwnerNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping multi-node e2e in short mode")
	}
	nodes := multiNodeURLs(t)
	client := NewHTTPClient()
	for _, n := range nodes {
		require.NoError(t, WaitForHealth(client, n), "node %s should be healthy", n)
	}
	owner, other := nodes[0], nodes[1]
	dir := WorkflowsDirForTests(t)
	UpsertSchema(t, client, owner, dir, "ask-and-wait-example")
	UpsertSchema(t, client, owner, dir, "message-received-example")
	phone := fmt.Sprintf("55%d", time.Now().UnixNano())

	waiting := triggerWith(t, client, owner, "ask-and-wait-example", map[string]any{"phone": phone})
	_, err := WaitForWorkflowStatus(client, owner, waiting, "sleeping", DefaultStatusTimeout)
	require.NoError(t, err, "workflow should wait for the customer")
	triggerWith(t, client, other, "message-received-example",
		map[string]any{"from": phone, "message": map[string]any{"text": "yes"}})

	resp, err := WaitForWorkflowTerminal(client, owner, waiting, signalResolveBudget)
	require.NoError(t, err, "the message received on %s never reached the workflow on %s (%q)", other, owner, statusOf(resp))
	require.Equal(t, "finished", resp.Status)
}
