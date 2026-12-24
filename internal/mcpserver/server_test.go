package mcpserver_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/mux"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/mcpserver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type apiCall struct {
	method string
	path   string
	authz  string
	body   map[string]any
}

// fakeAPI stands in for the engine router and records what the tools ask of it.
type fakeAPI struct {
	mu    sync.Mutex
	calls []apiCall
}

func (f *fakeAPI) handler() http.Handler {
	r := mux.NewRouter()
	record := func(req *http.Request) {
		call := apiCall{method: req.Method, path: req.URL.Path, authz: req.Header.Get("Authorization")}
		if raw, _ := io.ReadAll(req.Body); len(raw) > 0 {
			_ = json.Unmarshal(raw, &call.body)
		}
		f.mu.Lock()
		f.calls = append(f.calls, call)
		f.mu.Unlock()
	}
	r.HandleFunc("/v1/workflows/trigger", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaId":"s1","workflowId":"wf-1","code":"OK"}`))
	}).Methods(http.MethodPost)
	r.HandleFunc("/v1/schemas/{schemaID}/validate", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"valid":false}`))
	}).Methods(http.MethodPost)
	r.HandleFunc("/v1/schemas/{schemaID}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"schemaId":"` + mux.Vars(req)["schemaID"] + `"}`))
	}).Methods(http.MethodPut)
	r.HandleFunc("/v1/data-models/{modelID}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"id":"` + mux.Vars(req)["modelID"] + `"}`))
	}).Methods(http.MethodGet, http.MethodPut)
	r.HandleFunc("/v1/data-models/{modelID}/from-sql", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"created":true}`))
	}).Methods(http.MethodPost)
	r.HandleFunc("/v1/packages/{packageID:.+}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"id":"` + mux.Vars(req)["packageID"] + `"}`))
	}).Methods(http.MethodGet)
	r.HandleFunc("/v1/workflows/{workflowID}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"workflow not found"}`))
	}).Methods(http.MethodGet)
	return r
}

func (f *fakeAPI) lastCall(t *testing.T) apiCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.NotEmpty(t, f.calls)
	return f.calls[len(f.calls)-1]
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func connect(t *testing.T, api http.Handler) *mcp.ClientSession {
	t.Helper()
	srv := httptest.NewServer(mcpserver.NewHandler(api, false))
	t.Cleanup(srv.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   srv.URL,
		HTTPClient: &http.Client{Transport: bearerTransport{token: "fuse_key"}},
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func textOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	require.Len(t, res.Content, 1)
	text, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	return text.Text
}

func TestNewHandler_ListsEngineTools(t *testing.T) {
	session := connect(t, (&fakeAPI{}).handler())

	res, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)

	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		assert.NotEmpty(t, tool.Description, tool.Name)
		assert.NotNil(t, tool.InputSchema, tool.Name)
	}
	sort.Strings(names)
	assert.Equal(t, []string{
		"cancel_test_run", "compare_test_runs", "create_data_model_from_sql", "get_data_model",
		"get_package", "get_schema", "get_test_run", "get_test_set",
		"get_workflow", "get_workflow_trace", "list_awakeables", "list_data_models",
		"list_packages", "list_schemas", "list_test_results", "list_test_runs",
		"list_test_sets", "resolve_awakeable", "run_test_set", "save_test_examples",
		"save_test_set", "trigger_workflow", "upsert_data_model", "upsert_schema",
		"validate_schema",
	}, names)
}

func TestNewHandler_ClientsDoNotWaitForToolChanges(t *testing.T) {
	session := connect(t, (&fakeAPI{}).handler())

	tools := session.InitializeResult().Capabilities.Tools

	require.NotNil(t, tools)
	assert.False(t, tools.ListChanged, "clients would keep a request open")
}

func TestNewHandler_TriggerWorkflowCallsTheAPIWithTheCallersKey(t *testing.T) {
	api := &fakeAPI{}
	session := connect(t, api.handler())

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "trigger_workflow",
		Arguments: map[string]any{"schemaID": "s1", "idempotencyKey": "k1"},
	})

	require.NoError(t, err)
	assert.False(t, res.IsError)
	assert.JSONEq(t, `{"schemaId":"s1","workflowId":"wf-1","code":"OK"}`, textOf(t, res))
	call := api.lastCall(t)
	assert.Equal(t, http.MethodPost, call.method)
	assert.Equal(t, "/v1/workflows/trigger", call.path)
	assert.Equal(t, "Bearer fuse_key", call.authz)
	assert.Equal(t, map[string]any{"schemaID": "s1", "idempotencyKey": "k1"}, call.body)
}

func TestNewHandler_GetPackageKeepsSlashesInTheID(t *testing.T) {
	api := &fakeAPI{}
	session := connect(t, api.handler())

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_package",
		Arguments: map[string]any{"packageId": "fuse/pkg/logic"},
	})

	require.NoError(t, err)
	assert.False(t, res.IsError)
	assert.Equal(t, "/v1/packages/fuse/pkg/logic", api.lastCall(t).path)
}

func TestNewHandler_APIErrorBecomesToolError(t *testing.T) {
	session := connect(t, (&fakeAPI{}).handler())

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_workflow",
		Arguments: map[string]any{"workflowId": "missing"},
	})

	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, textOf(t, res), "HTTP 404")
	assert.Contains(t, textOf(t, res), "workflow not found")
}

func TestNewHandler_MissingRequiredArgumentIsRejected(t *testing.T) {
	api := &fakeAPI{}
	session := connect(t, api.handler())

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_package",
		Arguments: map[string]any{},
	})

	if err == nil {
		assert.True(t, res.IsError)
	}
	assert.Empty(t, api.calls, "an invalid call must not reach the API")
}

func TestNewHandler_UpsertSchemaAcceptsDurationStrings(t *testing.T) {
	api := &fakeAPI{}
	session := connect(t, api.handler())

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "upsert_schema",
		Arguments: map[string]any{
			"schemaId": "s1",
			"schema": map[string]any{
				"id":      "s1",
				"name":    "s1",
				"timeout": map[string]any{"total": "5m"},
				"nodes": []any{map[string]any{
					"id":       "n1",
					"function": "fuse/pkg/debug/nil",
					"retry": map[string]any{
						"maxAttempts": 3,
						"backoff":     map[string]any{"type": "exponential", "initialInterval": "2s", "maxInterval": "30s"},
					},
				}},
				"edges": []any{},
			},
		},
	})

	require.NoError(t, err)
	require.False(t, res.IsError, textOf(t, res))
	schema := api.lastCall(t).body
	assert.Equal(t, "5m0s", schema["timeout"].(map[string]any)["total"])
	node := schema["nodes"].([]any)[0].(map[string]any)
	backoff := node["retry"].(map[string]any)["backoff"].(map[string]any)
	assert.Equal(t, "2s", backoff["initialInterval"])
}

func TestNewHandler_PublicHostNameOverLoopback(t *testing.T) {
	tests := []struct {
		name         string
		keysRequired bool
		wantStatus   int
	}{
		{name: "behind a proxy with API keys", keysRequired: true, wantStatus: http.StatusOK},
		{name: "open engine refuses DNS rebinding", wantStatus: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(mcpserver.NewHandler((&fakeAPI{}).handler(), tt.keysRequired))
			defer srv.Close()
			req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(
				`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`))
			require.NoError(t, err)
			req.Host = "fuse.example.com"
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")

			res, err := http.DefaultClient.Do(req)

			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			assert.Equal(t, tt.wantStatus, res.StatusCode)
		})
	}
}

func TestNewHandler_DataModelTools(t *testing.T) {
	tests := []struct {
		tool   string
		args   map[string]any
		method string
		path   string
		body   map[string]any
	}{
		{
			tool: "get_data_model", args: map[string]any{"reference": "customer@2"},
			method: http.MethodGet, path: "/v1/data-models/customer@2",
		},
		{
			tool: "upsert_data_model", args: map[string]any{"modelId": "customer", "schema": map[string]any{"type": "object"}},
			method: http.MethodPut, path: "/v1/data-models/customer", body: map[string]any{"type": "object"},
		},
		{
			tool:   "create_data_model_from_sql",
			args:   map[string]any{"modelId": "customer", "driver": "mysql", "credential": "erp", "table": "customers", "dryRun": true},
			method: http.MethodPost, path: "/v1/data-models/customer/from-sql",
			body: map[string]any{"driver": "mysql", "credential": "erp", "table": "customers", "dryRun": true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.tool, func(t *testing.T) {
			api := &fakeAPI{}
			session := connect(t, api.handler())

			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tt.tool, Arguments: tt.args})

			require.NoError(t, err)
			require.False(t, res.IsError, textOf(t, res))
			call := api.lastCall(t)
			assert.Equal(t, tt.method, call.method)
			assert.Equal(t, tt.path, call.path)
			assert.Equal(t, tt.body, call.body)
		})
	}
}

// A schema with fields of the wrong type must reach the API, which reports all of them.
func TestNewHandler_ValidateSchemaPassesTheSchemaAsItIs(t *testing.T) {
	api := &fakeAPI{}
	session := connect(t, api.handler())
	schema := map[string]any{"name": float64(1), "nodes": "none", "extra": true}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "validate_schema",
		Arguments: map[string]any{"schemaId": "s1", "schema": schema},
	})

	require.NoError(t, err)
	assert.False(t, res.IsError)
	assert.JSONEq(t, `{"valid":false}`, textOf(t, res))
	call := api.lastCall(t)
	assert.Equal(t, http.MethodPost, call.method)
	assert.Equal(t, "/v1/schemas/s1/validate", call.path)
	assert.Equal(t, schema, call.body)
}

func TestTestSetTools_CallTheAPI(t *testing.T) {
	tests := map[string]struct {
		args         map[string]any
		method, path string
		query, body  string
	}{
		"save_test_set": {
			args:   map[string]any{"testSetId": "a b", "schemaId": "s", "step": "sort", "checks": []any{map[string]any{"name": "team", "field": "output.label", "kind": "label"}}},
			method: "PUT", path: "/v1/test-sets/a b",
			body: `{"schemaId":"s","step":"sort","checks":[{"name":"team","field":"output.label","kind":"label"}]}`,
		},
		"save_test_examples": {
			args:   map[string]any{"testSetId": "t", "examples": []any{map[string]any{"input": map[string]any{"input": "hi"}, "expected": map[string]any{"team": nil}}}},
			method: "PUT", path: "/v1/test-sets/t/examples",
			body: `{"examples":[{"input":{"input":"hi"},"expected":{"team":null}}]}`,
		},
		"run_test_set": {
			args:   map[string]any{"testSetId": "t", "name": "n", "overrides": []any{map[string]any{"step": "sort", "input": "temperature", "value": 0}}},
			method: "POST", path: "/v1/test-sets/t/runs",
			body: `{"name":"n","overrides":[{"step":"sort","input":"temperature","value":0}]}`,
		},
		"list_test_sets":    {method: "GET", path: "/v1/test-sets"},
		"get_test_set":      {args: map[string]any{"testSetId": "t"}, method: "GET", path: "/v1/test-sets/t"},
		"list_test_runs":    {args: map[string]any{"testSetId": "t"}, method: "GET", path: "/v1/test-sets/t/runs"},
		"get_test_run":      {args: map[string]any{"runId": "r"}, method: "GET", path: "/v1/test-runs/r"},
		"list_test_results": {args: map[string]any{"runId": "r", "status": "failed", "limit": 5}, method: "GET", path: "/v1/test-runs/r/results", query: "limit=5&status=failed"},
		"cancel_test_run":   {args: map[string]any{"runId": "r"}, method: "POST", path: "/v1/test-runs/r/cancel"},
		"compare_test_runs": {args: map[string]any{"baseRunId": "r", "candidateRunId": "q"}, method: "GET", path: "/v1/test-runs/r/compare/q"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var method, path, query, body string
			api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				method, path, query, body = r.Method, r.URL.Path, r.URL.RawQuery, string(raw)
				_, _ = io.WriteString(w, "{}")
			})

			res, err := connect(t, api).CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: tt.args})

			require.NoError(t, err)
			require.False(t, res.IsError, textOf(t, res))
			assert.Equal(t, []string{tt.method, tt.path, tt.query}, []string{method, path, query})
			if tt.body == "" {
				assert.Empty(t, body)
			} else {
				assert.JSONEq(t, tt.body, body)
			}
		})
	}
}
