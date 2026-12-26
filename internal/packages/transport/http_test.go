package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// worker starts a fake package worker that answers with status and body and records the request.
func worker(t *testing.T, status int, body string) (*httptest.Server, *ExecuteRequest, *http.Header) {
	t.Helper()
	var got ExecuteRequest
	var headers http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, ExecutePath, r.URL.Path)
		headers = r.Header.Clone()
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &got, &headers
}

func execInfo(t *testing.T, input map[string]any) *workflow.ExecutionInfo {
	t.Helper()
	in, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)
	return workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "customer-a", in)
}

func TestHTTPFunctionTransport_ExecuteSync(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantErr    string
		wantStatus workflow.FunctionOutputStatus
		wantData   map[string]any
	}{
		{name: "finished", status: http.StatusOK, body: `{"status":"success","data":{"title":"Example"}}`, wantStatus: workflow.FunctionSuccess, wantData: map[string]any{"title": "Example"}},
		{name: "status defaults to success", status: http.StatusOK, body: `{"data":{"n":1}}`, wantStatus: workflow.FunctionSuccess, wantData: map[string]any{"n": float64(1)}},
		{name: "function error", status: http.StatusOK, body: `{"status":"error","data":{"error":"timeout"}}`, wantStatus: workflow.FunctionError, wantData: map[string]any{"error": "timeout"}},
		{name: "accepted cannot be awaited", status: http.StatusAccepted, wantErr: "synchronous call cannot wait"},
		{name: "worker failure", status: http.StatusBadGateway, body: "boom", wantErr: "HTTP 502: boom"},
		{name: "not an output", status: http.StatusOK, body: "<html>", wantErr: "not a function output"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := worker(t, tt.status, tt.body)
			tr := NewHTTPFunctionTransport(srv.URL+"/", "browser/playwright", "run", nil)

			res, err := tr.ExecuteSync(execInfo(t, map[string]any{"url": "https://example.com"}))

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantStatus, res.Output.Status)
			assert.Equal(t, tt.wantData, res.Output.Data)
		})
	}
}

func TestHTTPFunctionTransport_SendsCallContextAndToken(t *testing.T) {
	ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Second, Token: "worker-token"})
	t.Cleanup(func() { ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Minute}) })
	srv, got, headers := worker(t, http.StatusOK, `{"status":"success","data":{}}`)
	tr := NewHTTPFunctionTransport(srv.URL, "browser/playwright", "run", nil)
	info := execInfo(t, map[string]any{"url": "https://example.com", "password": secrets.NewSecretValue("s3cret")})

	_, err := tr.ExecuteSync(info)

	require.NoError(t, err)
	assert.Equal(t, "Bearer worker-token", headers.Get("Authorization"))
	assert.Equal(t, "browser/playwright", got.PackageID)
	assert.Equal(t, "run", got.FunctionID)
	assert.Equal(t, "wf-1", got.WorkflowID)
	assert.Equal(t, info.ExecID.String(), got.ExecID)
	assert.Equal(t, info.StepKey, got.StepKey)
	assert.Equal(t, "customer-a", got.Environment)
	assert.Equal(t, "https://example.com", got.Input["url"])
	assert.Equal(t, "s3cret", got.Input["password"], "the worker gets secret values in plaintext, like an internal function")
}

func TestHTTPFunctionTransport_TimeoutIsAnError(t *testing.T) {
	ConfigureHTTP(HTTPOptions{Timeout: 50 * time.Millisecond})
	t.Cleanup(func() { ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Minute}) })
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)

	_, err := NewHTTPFunctionTransport(srv.URL, "p", "f", nil).ExecuteSync(execInfo(t, nil))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "call worker")
}

func TestCheckEndpoint(t *testing.T) {
	ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Second, AllowedHosts: []string{"browser-worker", "10.0.0.5:9100"}})
	t.Cleanup(func() { ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Minute}) })
	tests := []struct {
		name     string
		endpoint string
		wantErr  bool
	}{
		{name: "listed hostname, any port", endpoint: "http://browser-worker:9100"},
		{name: "listed hostname is case insensitive", endpoint: "https://Browser-Worker"},
		{name: "listed host and port", endpoint: "http://10.0.0.5:9100/base"},
		{name: "listed host on another port", endpoint: "http://10.0.0.5:9200", wantErr: true},
		{name: "unlisted host", endpoint: "http://attacker.example", wantErr: true},
		{name: "not http", endpoint: "file:///etc/passwd", wantErr: true},
		{name: "no host", endpoint: "http://", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckEndpoint(tt.endpoint)
			if tt.wantErr {
				assert.ErrorIs(t, err, ErrEndpointNotAllowed)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestCheckEndpoint_NoAllowlistAcceptsAnyHTTPHost(t *testing.T) {
	ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Second})
	t.Cleanup(func() { ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Minute}) })

	assert.NoError(t, CheckEndpoint("http://anything.example:9100"))
	assert.ErrorIs(t, CheckEndpoint("ftp://anything.example"), ErrEndpointNotAllowed)
}

func TestHTTPFunctionTransport_UnlistedHostIsNotCalled(t *testing.T) {
	ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Second, Token: "worker-token", AllowedHosts: []string{"browser-worker"}})
	t.Cleanup(func() { ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Minute}) })
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	t.Cleanup(srv.Close)

	_, err := NewHTTPFunctionTransport(srv.URL, "acme/browser", "run", nil).ExecuteSync(execInfo(t, nil))

	require.ErrorIs(t, err, ErrEndpointNotAllowed)
	assert.False(t, called, "the input and the token must not reach an unlisted host")
}

func TestHTTPFunctionTransport_DoesNotFollowRedirects(t *testing.T) {
	ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Second, Token: "worker-token"})
	t.Cleanup(func() { ConfigureHTTP(HTTPOptions{Timeout: 5 * time.Minute}) })
	redirected := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected = true }))
	t.Cleanup(target.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+ExecutePath, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	_, err := NewHTTPFunctionTransport(srv.URL, "acme/browser", "run", nil).ExecuteSync(execInfo(t, nil))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP 307")
	assert.False(t, redirected)
}

func TestHTTPFunctionTransport_TruncatesFailedWorkerBody(t *testing.T) {
	srv, _, _ := worker(t, http.StatusInternalServerError, strings.Repeat("x", 64<<10))

	_, err := NewHTTPFunctionTransport(srv.URL, "acme/browser", "run", nil).ExecuteSync(execInfo(t, nil))

	require.Error(t, err)
	assert.Less(t, len(err.Error()), maxWorkerErrorBytes+128)
	assert.Contains(t, err.Error(), "(truncated)")
}

func TestHTTPOptions_Validate(t *testing.T) {
	tests := []struct {
		name    string
		opts    HTTPOptions
		wantErr bool
	}{
		{name: "no token, no allowlist", opts: HTTPOptions{}},
		{name: "token with allowlist", opts: HTTPOptions{Token: "t", AllowedHosts: []string{"worker:8080"}}},
		{name: "allowlist without token", opts: HTTPOptions{AllowedHosts: []string{"worker"}}},
		{name: "token without allowlist", opts: HTTPOptions{Token: "t"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.opts.Validate()
			if tt.wantErr {
				assert.ErrorIs(t, err, ErrTokenWithoutAllowedHosts)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestHTTPFunctionTransport_SavesTheFilesOfTheWorker(t *testing.T) {
	objects := objectstore.NewMemoryObjectStore()
	store := files.New(objects)
	answer := `{"data":{"n":1},"files":[{"file":"shots/a.png","contentBase64":"iVBORw=="}]}`
	srv, got, _ := worker(t, http.StatusOK, answer)
	tr := NewHTTPFunctionTransport(srv.URL, "acme/browser", "run", store).(*HTTPFunctionTransport)

	out, _, err := tr.call(execInfo(t, nil), store)

	require.NoError(t, err)
	assert.True(t, got.AcceptsFiles)
	assert.Equal(t, map[string]any{"n": float64(1)}, out.Data)
	data, err := store.Get(t.Context(), "shots/a.png")
	require.NoError(t, err)
	assert.Equal(t, []byte("\x89PNG"), data)

	// An agent tool call must not write files.
	*got = ExecuteRequest{}
	_, err = tr.ExecuteSync(execInfo(t, nil))
	require.ErrorContains(t, err, "cannot save")
	assert.False(t, got.AcceptsFiles)
}

func TestHTTPFunctionTransport_RefusesAFileKeyOutsideOfTheFiles(t *testing.T) {
	store := files.New(objectstore.NewMemoryObjectStore())
	srv, _, _ := worker(t, http.StatusOK, `{"files":[{"file":"../schemas/x","contentBase64":""}]}`)
	tr := NewHTTPFunctionTransport(srv.URL, "acme/browser", "run", store).(*HTTPFunctionTransport)

	_, _, err := tr.call(execInfo(t, nil), store)

	require.ErrorIs(t, err, files.ErrInvalidKey)
}
