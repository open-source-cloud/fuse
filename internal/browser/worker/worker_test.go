package worker

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/browser/browsertest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func call(t *testing.T, w http.Handler, token string, req transport.ExecuteRequest) (int, workflow.FunctionOutput) {
	t.Helper()
	body, err := json.Marshal(req)
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, transport.ExecutePath, bytes.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	w.ServeHTTP(rec, r)
	var out workflow.FunctionOutput
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	}
	return rec.Code, out
}

func runRequest(input map[string]any) transport.ExecuteRequest {
	return transport.ExecuteRequest{PackageID: PackageID, FunctionID: FunctionRun, WorkflowID: "wf-1", ExecID: "e-1", Input: input}
}

func TestWorker_RunReturnsTheResults(t *testing.T) {
	engine := browsertest.NewEngine()
	engine.Text = "Example Domain"
	w := New(engine, Config{})

	code, out := call(t, w, "", runRequest(map[string]any{
		"steps": []any{
			map[string]any{"action": "goto", "url": "https://example.com"},
			map[string]any{"action": "text", "selector": "h1", "name": "heading"},
		},
	}))

	require.Equal(t, http.StatusOK, code)
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "https://example.com", out.Data["url"])
	assert.Equal(t, map[string]any{"heading": "Example Domain"}, out.Data["results"])
}

func TestWorker_InvalidStepsAreAFunctionError(t *testing.T) {
	engine := browsertest.NewEngine()
	w := New(engine, Config{})

	code, out := call(t, w, "", runRequest(map[string]any{"steps": []any{map[string]any{"action": "click", "selector": "a"}}}))

	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "first step must be goto")
	assert.Empty(t, engine.Calls, "no browser work for invalid steps")
}

func TestWorker_PageTextCutsLongText(t *testing.T) {
	engine := browsertest.NewEngine()
	engine.Text = strings.Repeat("a", 30)
	w := New(engine, Config{})

	_, out := call(t, w, "", transport.ExecuteRequest{PackageID: PackageID, FunctionID: FunctionPageText,
		Input: map[string]any{"url": "https://example.com", "maxChars": 10}})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, strings.Repeat("a", 10), out.Data["text"])
	assert.Equal(t, true, out.Data["truncated"])
	assert.Equal(t, "Example", out.Data["title"])
}

func TestWorker_RejectsCallsWithoutTheToken(t *testing.T) {
	w := New(browsertest.NewEngine(), Config{Token: "secret"})
	req := runRequest(map[string]any{"steps": []any{map[string]any{"action": "goto", "url": "https://example.com"}}})

	code, _ := call(t, w, "", req)
	assert.Equal(t, http.StatusUnauthorized, code)
	code, _ = call(t, w, "wrong", req)
	assert.Equal(t, http.StatusUnauthorized, code)
	code, _ = call(t, w, "secret", req)
	assert.Equal(t, http.StatusOK, code)
}

func TestWorker_UnknownPackageOrFunction(t *testing.T) {
	w := New(browsertest.NewEngine(), Config{})

	code, _ := call(t, w, "", transport.ExecuteRequest{PackageID: "other/pkg", FunctionID: FunctionRun})
	assert.Equal(t, http.StatusNotFound, code)
	_, out := call(t, w, "", transport.ExecuteRequest{PackageID: PackageID, FunctionID: "fly"})
	assert.Equal(t, workflow.FunctionError, out.Status)
}

func TestWorker_WaitsForAFreeSessionUntilTheTimeout(t *testing.T) {
	engine := browsertest.NewEngine()
	engine.Block = make(chan struct{})
	w := New(engine, Config{PoolSize: 1, RunTimeout: 100 * time.Millisecond})
	req := runRequest(map[string]any{"steps": []any{map[string]any{"action": "goto", "url": "https://example.com"}}})

	first := make(chan workflow.FunctionOutput, 1)
	go func() { _, out := call(t, w, "", req); first <- out }()
	time.Sleep(20 * time.Millisecond)
	_, second := call(t, w, "", req)

	assert.Equal(t, workflow.FunctionError, second.Status)
	assert.Contains(t, second.Data["error"], "no free browser session")
	close(engine.Block)
	<-first
}

func TestPackage_PointsAtTheWorker(t *testing.T) {
	pkg := Package("http://browser-worker:9100")

	require.NoError(t, pkg.Validate())
	assert.Equal(t, "http://browser-worker:9100", pkg.Endpoint)
	require.Len(t, pkg.Functions, 2)
	for _, fn := range pkg.Functions {
		assert.Equal(t, "http", string(fn.Metadata.Transport), fn.ID)
	}
}

func TestWorker_OversizedResultIsAFunctionError(t *testing.T) {
	engine := browsertest.NewEngine()
	engine.Text = strings.Repeat("a", maxResponseBytes+1)
	w := New(engine, Config{})

	code, out := call(t, w, "", runRequest(map[string]any{
		"steps": []any{
			map[string]any{"action": "goto", "url": "https://example.com"},
			map[string]any{"action": "text"},
		},
	}))

	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "byte limit")
}

func TestRedactURLs(t *testing.T) {
	in := `page.goto: net::ERR_FAILED at https://user:pw@example.com/a/b?token=s3cret#frag; then "wss://x.io/s?k=v" and http://plain.io/p`
	got := redactURLs(in)

	assert.NotContains(t, got, "s3cret")
	assert.NotContains(t, got, "user:pw")
	assert.NotContains(t, got, "k=v")
	assert.Contains(t, got, "https://example.com/a/b?[redacted]")
	assert.Contains(t, got, "wss://x.io/s?[redacted]")
	assert.Contains(t, got, "http://plain.io/p")
}

func screenshotRequest(file string, accepts bool) transport.ExecuteRequest {
	req := runRequest(map[string]any{"steps": []any{
		map[string]any{"action": "goto", "url": "https://example.com"},
		map[string]any{"action": "screenshot", "file": file, "name": "home"},
	}})
	req.AcceptsFiles = accepts
	return req
}

func TestWorker_ReturnsAScreenshotAsAFile(t *testing.T) {
	body, err := json.Marshal(screenshotRequest("./shots/home.png", true))
	require.NoError(t, err)
	rec := httptest.NewRecorder()

	New(browsertest.NewEngine(), Config{}).ServeHTTP(rec,
		httptest.NewRequest(http.MethodPost, transport.ExecutePath, bytes.NewReader(body)))

	var out transport.ExecuteResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, map[string]any{"home": map[string]any{
		"file": "shots/home.png", "contentType": "image/png", "size": float64(4),
	}}, out.Data["results"])
	assert.Equal(t, []transport.OutputFile{{File: "shots/home.png", Content: []byte("\x89PNG")}}, out.Files)
}

func TestWorker_RefusesAFileItCannotDeliver(t *testing.T) {
	engine := browsertest.NewEngine()
	w := New(engine, Config{})

	_, out := call(t, w, "", screenshotRequest("home.png", false))
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "cannot save")

	_, out = call(t, w, "", screenshotRequest("../home.png", true))
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Empty(t, engine.Calls, "no browser is started for it")
}
