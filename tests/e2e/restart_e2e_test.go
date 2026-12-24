//go:build e2e && e2e_restart

package e2e

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// These tests kill the node that runs a workflow and check that another one carries on from what
// the database holds. They stop containers of the e2e stack, so they have their own build tag and
// run alone:
//
//	go test -tags="e2e e2e_restart" ./tests/e2e -run TestRestart -v -count=1

const (
	restartBudget = 90 * time.Second
	fnSleep       = "system/sleep"
)

func docker(t *testing.T, args ...string) {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), "docker", args...).CombinedOutput() //nolint:gosec // fixed arguments of this file
	require.NoError(t, err, "docker %v: %s", args, out)
}

// startAgain starts a killed node. Its name stays taken in etcd until the lease of the dead process
// ends (about 10 seconds), and until then the engine exits, so it is started until it stays up.
func startAgain(t *testing.T, container, url string) {
	t.Helper()
	hc := NewHTTPClient()
	require.Eventually(t, func() bool {
		docker(t, "start", container)
		code, _, err := GET(hc, url+"/health")
		return err == nil && code == http.StatusOK
	}, restartBudget, 2*time.Second, "%s should come back", container)
}

// runAndKill starts the schema on the first node, kills that node after the given time, and returns
// the trace of the finished workflow as another node tells it. The trace is stored when a workflow
// ends, so the moment to kill comes from the pauses in the schema.
func runAndKill(t *testing.T, schema fuse.Schema, after time.Duration) *fuse.ExecutionTrace {
	t.Helper()
	return runAndKillThen(t, schema, after, func(string) {})
}

// runAndKillThen calls then with the id of the workflow while its node is dead.
func runAndKillThen(t *testing.T, schema fuse.Schema, after time.Duration, then func(workflowID string)) *fuse.ExecutionTrace {
	t.Helper()
	container := os.Getenv("E2E_NODE_CONTAINER")
	if container == "" {
		container = "fuse-e2e-1"
	}
	hc := NewHTTPClient()
	owner, other := "http://localhost:9091", "http://localhost:9092"
	ownerClient, err := fuse.NewClient(owner, fuse.WithHTTPClient(hc))
	require.NoError(t, err)
	otherClient, err := fuse.NewClient(other, fuse.WithHTTPClient(hc))
	require.NoError(t, err)
	require.NoError(t, WaitForHealth(hc, owner))
	ctx, cancel := context.WithTimeout(context.Background(), 2*restartBudget)
	defer cancel()
	_, err = ownerClient.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)
	started, err := ownerClient.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
	require.NoError(t, err)

	time.Sleep(after)
	docker(t, "kill", container)
	t.Cleanup(func() { startAgain(t, container, owner) })
	status, err := GetWorkflowStatus(hc, other, started.WorkflowID)
	require.NoError(t, err)
	require.False(t, isTerminalStatus(status.Status), "the workflow ended before the node was killed: %s", status.Status)
	then(started.WorkflowID)

	final, err := WaitForWorkflowTerminal(hc, other, started.WorkflowID, restartBudget)
	require.NoError(t, err)
	require.Equal(t, finished, final.Status)
	trace, err := otherClient.GetWorkflowTrace(ctx, started.WorkflowID)
	require.NoError(t, err)
	return trace
}

// loopSchema adds up each item after a pause, and has one more node after the loop.
func loopSchema(id, bodyPause, afterPause string) fuse.Schema {
	schema := fuse.Schema{
		ID: "e2e-restart-" + id, Name: "e2e restart " + id,
		Nodes: []fuse.Node{
			{ID: "start", Function: fnNil}, {ID: "loop", Function: "system/foreach"},
			{ID: "add", Function: fnSum}, {ID: "pause", Function: fnSleep}, {ID: "next", Function: fnNil},
			{ID: "rest", Function: fnSleep}, {ID: "last", Function: fnNil},
		},
		Edges: []fuse.Edge{
			edge("start", "loop", inputs{"items": []any{[]any{1, 1}, []any{2, 2}, []any{3, 3}, []any{4, 4}}, "concurrency": 1}),
			edge("loop", "add", inputs{"values": from("loop.item")}),
			edge("add", "pause", inputs{"duration": bodyPause}),
			edge("pause", "next", nil),
			edge("loop", "rest", inputs{"duration": afterPause}),
			edge("rest", "last", nil),
		},
	}
	schema.Edges[1].Conditional = &fuse.EdgeCondition{Name: "each", Value: "each"}
	schema.Edges[4].Conditional = &fuse.EdgeCondition{Name: "done", Value: "done"}
	return schema
}

func sums(trace *fuse.ExecutionTrace) []any {
	added := outputs(trace, "add")
	all := make([]any, 0, len(added))
	for _, out := range added {
		all = append(all, out["sum"])
	}
	return all
}

func TestRestart_nodeKilledInsideALoop_everyItemIsStillDone(t *testing.T) {
	trace := runAndKill(t, loopSchema("inside", "2s", "1s"), 5*time.Second)

	// An interrupted loop starts again, so what was done before the kill is there twice.
	assert.Subset(t, sums(trace), []any{2.0, 4.0, 6.0, 8.0})
	assert.Len(t, outputs(trace, "last"), 1, "what comes after the loop runs once")
}

func TestRestart_nodeKilledAfterALoop_theLoopIsNotRepeated(t *testing.T) {
	trace := runAndKill(t, loopSchema("after", "10ms", "8s"), 3*time.Second)

	assert.ElementsMatch(t, []any{2.0, 4.0, 6.0, 8.0}, sums(trace))
	assert.Len(t, outputs(trace, "last"), 1)
}

func TestRestart_nodeKilledDuringASleep_theRestRunsOnce(t *testing.T) {
	schema := chain("restart-sleep",
		step{"before", fnSum, inputs{"values": []any{1, 2}}},
		step{"sleep", fnSleep, inputs{"duration": "6s"}},
		step{"after", fnSum, inputs{"values": []any{3, 4}}},
	)

	trace := runAndKill(t, schema, 2*time.Second)

	assert.Len(t, outputs(trace, "before"), 1, "a finished step does not run again")
	assert.Len(t, outputs(trace, "after"), 1)
}

// The person answers on another node while the one that asked is dead.
func TestRestart_nodeKilledWhileAPersonDecides_theAnswerCounts(t *testing.T) {
	mail, to := requireMail(t), newAddress("restart")

	trace := runAndKillThen(t, askSchema("restart-approval", to, "fail", mail), 3*time.Second, func(string) {
		link := approvalLink.FindString(mail.only(t, to).Text)
		require.NotEmpty(t, link)
		link = strings.Replace(link, "localhost:9091", "localhost:9092", 1)
		res, err := http.PostForm(link, url.Values{"decision": {"approve"}}) //nolint:gosec,noctx // the engine under test wrote the link
		require.NoError(t, err)
		_ = res.Body.Close()
		require.Equal(t, http.StatusOK, res.StatusCode)
	})

	assert.Len(t, outputs(trace, "yes"), 1)
	assert.Empty(t, outputs(trace, "no"))
	assert.Len(t, mail.ids(t, to), 1, "the person is asked once")
}

// Nobody knows if a call that was cut off did its work, so it is made again.
func TestRestart_nodeKilledDuringAQuery_theQueryRunsAgain(t *testing.T) {
	dsn := requireEnv(t, "E2E_SQL_DSN")
	schema := chain("restart-query",
		step{"before", fnSum, inputs{"values": []any{1, 2}}},
		step{"slow", "fuse/pkg/sql/query", inputs{"driver": "mysql", "dsn": dsn, "sql": "SELECT SLEEP(6) AS slept"}},
		step{"after", fnSum, inputs{"values": []any{3, 4}}},
	)

	trace := runAndKill(t, schema, 2*time.Second)

	assert.Len(t, outputs(trace, "before"), 1, "a finished step does not run again")
	assert.InDelta(t, 1, output(t, trace, "slow")["count"], 0)
	assert.Len(t, outputs(trace, "after"), 1)
}
