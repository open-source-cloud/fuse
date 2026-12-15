package transport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
			tr := NewHTTPFunctionTransport(srv.URL+"/", "fuse/pkg/browser", "run")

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
	tr := NewHTTPFunctionTransport(srv.URL, "fuse/pkg/browser", "run")
	info := execInfo(t, map[string]any{"url": "https://example.com", "password": secrets.NewSecretValue("s3cret")})

	_, err := tr.ExecuteSync(info)

	require.NoError(t, err)
	assert.Equal(t, "Bearer worker-token", headers.Get("Authorization"))
	assert.Equal(t, "fuse/pkg/browser", got.PackageID)
	assert.Equal(t, "run", got.FunctionID)
	assert.Equal(t, "wf-1", got.WorkflowID)
	assert.Equal(t, info.ExecID.String(), got.ExecID)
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

	_, err := NewHTTPFunctionTransport(srv.URL, "p", "f").ExecuteSync(execInfo(t, nil))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "call worker")
}
