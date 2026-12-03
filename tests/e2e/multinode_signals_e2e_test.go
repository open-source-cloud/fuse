//go:build e2e && e2e_multinode

package e2e

// Multi-node signal delivery tests.
//
// These tests reproduce the "signal lands on the wrong replica" gap documented in the
// Laravel Cloud relaunch roadmap (Phase 0): the awakeable resolve handler and the async
// function result handler deliver their message with a local Send to the workflow
// handler actor. When the HTTP request reaches a node that does not own the workflow
// (any replica behind a load balancer), the message is dropped, the awakeable is marked
// resolved in the database, and the workflow stays in "sleeping" forever.
//
// They are EXPECTED TO FAIL until durable signal delivery (workflow_signals +
// cluster.Coordinator, Phase 2) lands, so they sit behind their own build tag and are
// not part of the default e2e job.
//
// Run against the 3-node e2e stack (each node exposed on its own port):
//
//	docker compose --profile e2e up -d --wait
//	go test -tags="e2e e2e_multinode" ./tests/e2e -run TestMultiNode -v -count=1
//
// Override the node URLs with E2E_NODE_URLS (comma separated, at least two) and the
// engine database with E2E_DB_DSN (used to look up the awakeable ID).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

const (
	defaultNodeURLs     = "http://localhost:9091,http://localhost:9092,http://localhost:9093"
	awakeableSchemaID   = "awakeable-test"
	defaultE2EDBDSN     = "postgres://fuse:fuse@localhost:5432/fuse?sslmode=disable&search_path=fuse_e2e"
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

// waitForAwakeableID returns the pending awakeable of a workflow. The HTTP API does not
// expose awakeable IDs yet (they live only in the journal and the awakeables table), so the
// test reads them straight from the engine's Postgres database.
func waitForAwakeableID(t *testing.T, workflowID string, timeout time.Duration) (string, error) {
	t.Helper()
	dsn := os.Getenv("E2E_DB_DSN")
	if dsn == "" {
		dsn = defaultE2EDBDSN
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return "", fmt.Errorf("connect to E2E_DB_DSN: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	for {
		var id string
		err := conn.QueryRow(ctx,
			`SELECT awakeable_id FROM awakeables WHERE workflow_id = $1 AND status = 'pending' LIMIT 1`,
			workflowID).Scan(&id)
		if err == nil {
			return id, nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("no pending awakeable for %s within %s: %w", workflowID, timeout, err)
		case <-time.After(StatusPollInterval):
		}
	}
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

	awakeableID, err := waitForAwakeableID(t, wfID, DefaultStatusTimeout)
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

func statusOf(resp *WorkflowStatusResponse) string {
	if resp == nil {
		return "unknown"
	}
	return resp.Status
}
