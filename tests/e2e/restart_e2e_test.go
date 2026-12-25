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
	// etcdLease is a little more than the time etcd keeps the name of a dead node.
	etcdLease = 12 * time.Second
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
	}, restartBudget, 200*time.Millisecond, "%s should come back", container)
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

// A node that joins while another one does not answer must still start what it accepts.
func TestRestart_nodeBackWhilePeerHangs_startsWhatItAccepts(t *testing.T) {
	node, peer := "fuse-e2e-1", "fuse-e2e-3"
	url := "http://localhost:9091"
	hc := NewHTTPClient()
	client, err := fuse.NewClient(url, fuse.WithHTTPClient(hc))
	require.NoError(t, err)
	require.NoError(t, WaitForHealth(hc, url))
	schema := fuse.Schema{
		ID: "e2e-restart-peer-hangs", Name: "e2e restart peer hangs",
		Nodes: []fuse.Node{{ID: "start", Function: fnNil}, {ID: "last", Function: fnNil}},
		Edges: []fuse.Edge{edge("start", "last", nil)},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*restartBudget)
	defer cancel()
	_, err = client.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)

	docker(t, "kill", node)
	time.Sleep(etcdLease) // the node only stays up once its name is free, and the peer must still be listed then
	docker(t, "pause", peer)
	t.Cleanup(func() { docker(t, "unpause", peer) })
	startAgain(t, node, url)
	started, err := client.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
	require.NoError(t, err)

	final, err := WaitForWorkflowTerminal(hc, url, started.WorkflowID, 30*time.Second)
	require.NoError(t, err)
	assert.Equal(t, finished, final.Status)
}

// The answer to a trigger promises a run, so the run and its input must survive the node that gave
// the answer, even when it dies before it does anything else.
func TestRestart_nodeKilledRightAfterTheAnswer_theRunIsNotLost(t *testing.T) {
	const container, owner, other = "fuse-e2e-1", "http://localhost:9091", "http://localhost:9092"
	hc := NewHTTPClient()
	client, err := fuse.NewClient(owner, fuse.WithHTTPClient(hc))
	require.NoError(t, err)
	otherClient, err := fuse.NewClient(other, fuse.WithHTTPClient(hc))
	require.NoError(t, err)
	require.NoError(t, WaitForHealth(hc, owner))
	schema := fuse.Schema{
		ID: "e2e-restart-accepted", Name: "e2e restart accepted",
		Nodes: []fuse.Node{{ID: "start", Function: fnNil}, {ID: "add", Function: fnSum}},
		Edges: []fuse.Edge{edge("start", "add", inputs{"values": from("start.numbers")})},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*restartBudget)
	defer cancel()
	_, err = client.UpsertSchema(ctx, schema.ID, schema)
	require.NoError(t, err)

	const runs = 10
	ids := make([]string, 0, runs)
	for n := range runs {
		started, triggerErr := client.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{
			SchemaID: schema.ID, Input: map[string]any{"numbers": []any{n, 1}},
		})
		require.NoError(t, triggerErr)
		ids = append(ids, started.WorkflowID)
	}
	docker(t, "kill", container)
	t.Cleanup(func() { startAgain(t, container, owner) })

	for n, id := range ids {
		final, waitErr := WaitForWorkflowTerminal(hc, other, id, restartBudget)
		require.NoError(t, waitErr, "run %d", n)
		assert.Equal(t, finished, final.Status)
		trace, traceErr := otherClient.GetWorkflowTrace(ctx, id)
		require.NoError(t, traceErr)
		assert.Equal(t, []any{float64(n + 1)}, sums(trace), "run %d keeps its input", n)
	}
}

// An invalid timer used to stop the engine, and each node that took the workflow over stopped too.
func TestRestart_invalidTimerInASavedRun_failsTheNodeAndNotTheEngine(t *testing.T) {
	schema := chain("restart-timer",
		step{"sleep", fnSleep, inputs{"duration": "6s"}},
		step{"timer", "fuse/pkg/logic/timer", inputs{"timer": -1}},
	)
	schema.Nodes = append(schema.Nodes, fuse.Node{ID: "failed", Function: fnNil})
	onError := edge("timer", "failed", nil)
	onError.OnError = true
	schema.Edges = append(schema.Edges, onError)

	trace := runAndKill(t, schema, 2*time.Second)

	assert.Len(t, outputs(trace, "failed"), 1)
	require.NoError(t, WaitForHealth(NewHTTPClient(), "http://localhost:9092"))
}

// A window belongs to no replica: another one closes it.
func TestRestart_nodeKilledWhileADebounceWaits_theExecutionStillRuns(t *testing.T) {
	schema := chain("restart-debounce", step{"after", fnSum, inputs{"values": []any{3, 4}}})
	schema.Debounce = &fuse.Debounce{Wait: "5s"}

	trace := runAndKill(t, schema, time.Second)

	assert.Len(t, outputs(trace, "after"), 1)
}
