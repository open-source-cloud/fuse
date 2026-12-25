package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	runningTrace = `{"workflowId":"run-1","schemaId":"orders","status":"running","steps":[
		{"execId":"a","functionNodeId":"first","status":"completed","attempt":1,"startedAt":"2026-01-01T00:00:00Z","completedAt":"2026-01-01T00:00:01Z","duration":"1s"},
		{"execId":"b","functionNodeId":"second","status":"running","attempt":1,"startedAt":"2100-01-01T00:00:00Z"}]}`
	finishedTrace = `{"workflowId":"run-1","schemaId":"orders","status":"finished","duration":"2s","steps":[
		{"execId":"a","functionNodeId":"first","status":"completed","attempt":1,"startedAt":"2026-01-01T00:00:00Z","completedAt":"2026-01-01T00:00:01Z","duration":"1s"},
		{"execId":"b","functionNodeId":"second","status":"completed","attempt":1,"startedAt":"2026-01-01T00:00:01Z","completedAt":"2026-01-01T00:00:02Z","duration":"1s"}]}`
	failedTrace = `{"workflowId":"run-1","schemaId":"orders","status":"error","duration":"1s","error":"no stock","steps":[
		{"execId":"a","functionNodeId":"first","status":"failed","attempt":2,"startedAt":"2026-01-01T00:00:00Z","completedAt":"2026-01-01T00:00:01Z","duration":"1s","error":"no\u001b[2J stock"}]}`
	notSaved = ""
)

// runsEngine answers for the run "run-1" with one trace after the other, and keeps the requests.
type runsEngine struct {
	*httptest.Server
	traces   []string
	requests []string
}

func newRunsEngine(t *testing.T, traces ...string) *runsEngine {
	t.Helper()
	e := &runsEngine{traces: traces}
	mux := http.NewServeMux()
	reply := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			sent, _ := io.ReadAll(r.Body)
			e.requests = append(e.requests, strings.TrimSpace(r.URL.RequestURI()+" "+string(sent)))
			_, _ = io.WriteString(w, body)
		})
	}
	reply("POST /v1/workflows/trigger", `{"schemaId":"orders","workflowId":"run-1","code":"OK"}`)
	reply("GET /v1/workflows/run-1/result", `{"schemaId":"orders","workflowId":"run-1","status":"finished","output":{"total":3}}`)
	reply("GET /v1/workflows", `{"items":[{"workflowId":"run-1","schemaId":"orders","state":"finished"}],"total":5,"page":1,"size":1,"lastPage":5}`)
	reply("POST /v1/workflows/run-1/cancel", `{"workflowId":"run-1","status":"cancelled"}`)
	reply("POST /v1/workflows/run-1/retry", `{"originalWorkflowId":"run-1","newWorkflowId":"run-2","status":"running"}`)
	reply("POST /v1/workflows/run-1/replay", `{"sourceWorkflowId":"run-1","dryRun":true,"run":["second"],"reused":["first"]}`)
	reply("GET /v1/schemas", `{"items":[{"schemaID":"orders","name":"Orders"},{"schemaID":"old","name":"Old","enabled":false,"disabledAt":"2026-12-01T00:00:00Z"}]}`)
	mux.HandleFunc("GET /v1/workflows/run-1/trace", func(w http.ResponseWriter, _ *http.Request) {
		trace := e.traces[0]
		if len(e.traces) > 1 {
			e.traces = e.traces[1:]
		}
		if trace == notSaved {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, trace)
	})
	e.Server = httptest.NewServer(mux)
	t.Cleanup(e.Close)
	t.Setenv(serverEnv, e.URL)
	return e
}

func TestRun_FollowsToTheResult(t *testing.T) {
	newComputer(t)
	engine := newRunsEngine(t, notSaved, runningTrace, runningTrace, finishedTrace)

	stdout, stderr, err := runCLI(t, nil, "run", "orders", "--input", `{"order":42}`)

	require.NoError(t, err)
	assert.JSONEq(t, `{"total":3}`, stdout, "the output is only the result")
	assert.Equal(t, 1, strings.Count(stderr, "first"), "a step is printed once")
	assert.Equal(t, 1, strings.Count(stderr, "second"))
	assert.Equal(t, `/v1/workflows/trigger {"schemaID":"orders","input":{"order":42}}`, engine.requests[0])
}

func TestRun_ThatFailsHasItsOwnExitCode(t *testing.T) {
	newComputer(t)
	newRunsEngine(t, failedTrace)

	_, stderr, err := runCLI(t, nil, "run", "orders")

	require.ErrorContains(t, err, "no stock")
	assert.Equal(t, exitRunFailed, exitCode(err))
	assert.NotContains(t, stderr, "\x1b[2J", "a workflow cannot send commands to the terminal")
}

func TestRun_JSONHasTheResultAlsoOfAFailure(t *testing.T) {
	newComputer(t)
	newRunsEngine(t, failedTrace)

	stdout, _, err := runCLI(t, nil, "run", "orders", "--json")

	assert.Equal(t, exitRunFailed, exitCode(err))
	var result fuse.WorkflowResult
	require.NoError(t, json.Unmarshal([]byte(stdout), &result))
	assert.Equal(t, "run-1", result.WorkflowID)
}

func TestRuns_WithoutAnIDUseTheLastRun(t *testing.T) {
	newComputer(t)
	engine := newRunsEngine(t, finishedTrace)

	_, _, err := runCLI(t, nil, "runs", "show")
	require.ErrorContains(t, err, "give the id of a run")
	assert.Equal(t, exitUsage, exitCode(err))

	_, _, err = runCLI(t, nil, "run", "orders", "--detach")
	require.NoError(t, err)
	stdout, _, err := runCLI(t, nil, "runs", "show")
	require.NoError(t, err)
	assert.Contains(t, stdout, "run-1")

	_, _, err = runCLI(t, nil, "runs", "cancel", "--reason", "wrong order")
	require.NoError(t, err)
	assert.Contains(t, engine.requests[len(engine.requests)-1], "wrong order")

	stdout, _, err = runCLI(t, nil, "runs", "replay", "--from", "second", "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, stdout, "would run again: second")
	assert.Contains(t, engine.requests[len(engine.requests)-1], `"fromNode":"second"`)

	stdout, _, err = runCLI(t, nil, "runs", "retry", "--from-start")
	require.NoError(t, err)
	assert.Contains(t, stdout, "run-2")
	assert.Contains(t, engine.requests[len(engine.requests)-1], fuse.RetryFromScratch)
}

func TestRuns_ListSendsTheFilters(t *testing.T) {
	newComputer(t)
	engine := newRunsEngine(t, finishedTrace)

	stdout, _, err := runCLI(t, nil, "runs", "-w", "orders", "--status", "finished", "-n", "1")

	require.NoError(t, err)
	assert.Equal(t, []string{"/v1/workflows?schemaId=orders&size=1&status=finished"}, engine.requests)
	assert.Contains(t, stdout, "run-1")
	assert.Contains(t, stdout, "and 4 more")
}

func TestWorkflowList(t *testing.T) {
	newComputer(t)
	newRunsEngine(t, finishedTrace)

	stdout, _, err := runCLI(t, nil, "workflow", "list")

	require.NoError(t, err)
	assert.Regexp(t, `orders\s+on\s+Orders\nold\s+off\s+Old`, stdout)
}

func TestReadInput(t *testing.T) {
	file := filepath.Join(t.TempDir(), "input.json")
	require.NoError(t, os.WriteFile(file, []byte(`{"a":1}`), 0o600))
	want := map[string]any{"a": 1.0}

	for _, value := range []string{`{"a":1}`, "@" + file, "-"} {
		got, err := readInput(strings.NewReader(`{"a":1}`), value)
		require.NoError(t, err, value)
		assert.Equal(t, want, got, value)
	}
	for _, value := range []string{"[1]", "null", "{", "@missing.json", "a"} {
		_, err := readInput(nil, value)
		assert.Error(t, err, value)
	}
}

func TestExplain_LeavesTheRequestOut(t *testing.T) {
	err := &fuse.APIError{StatusCode: http.StatusNotFound, Method: "GET", Path: "/v1/x", Code: "ENTITY_NOT_FOUND", Message: "schema x not found"}

	assert.True(t, strings.HasPrefix(explain(err), "schema x not found\n"), explain(err))
}
