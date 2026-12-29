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

// testAuthz is what connect sends, and every call to the API must carry on.
const testAuthz = "Bearer fuse_key"

type apiCall struct {
	method string
	path   string
	query  string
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
		call := apiCall{method: req.Method, path: req.URL.Path, query: req.URL.RawQuery, authz: req.Header.Get("Authorization")}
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
	}).Methods(http.MethodPut, http.MethodDelete)
	r.HandleFunc("/v1/schemas/{schemaID}/{action:disable|enable}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{}`))
	}).Methods(http.MethodPost)
	r.HandleFunc("/v1/data-models/{modelID}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"id":"` + mux.Vars(req)["modelID"] + `"}`))
	}).Methods(http.MethodGet, http.MethodPut)
	r.HandleFunc("/v1/data-models/{modelID}/from-sql", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"created":true}`))
	}).Methods(http.MethodPost)
	r.HandleFunc("/v1/data-tables/{table}/query", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"rows":[]}`))
	}).Methods(http.MethodPost)
	r.HandleFunc("/v1/data-tables/{table}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"name":"products"}`))
	}).Methods(http.MethodPut)
	r.HandleFunc("/v1/packages/{packageID:.+}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"id":"` + mux.Vars(req)["packageID"] + `"}`))
	}).Methods(http.MethodGet, http.MethodDelete)
	r.HandleFunc("/v1/workflows/{workflowID}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"workflow not found"}`))
	}).Methods(http.MethodGet)
	r.HandleFunc("/v1/workflows", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"items":[],"total":0}`))
	}).Methods(http.MethodGet)
	r.HandleFunc("/v1/ai/spend", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{"items":[],"total":0}`))
	}).Methods(http.MethodGet)
	schedules := func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{}`))
	}
	r.HandleFunc("/v1/schedules", schedules)
	r.PathPrefix("/v1/schemas/{schemaID}/schedule").HandlerFunc(schedules)
	r.HandleFunc("/v1/workflows/{workflowID}/{action:cancel|retry|replay}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{}`))
	}).Methods(http.MethodPost)
	r.HandleFunc("/v1/replays", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{}`))
	})
	r.HandleFunc("/v1/replays/{batchID}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{}`))
	})
	r.HandleFunc("/v1/replays/{batchID}/cancel", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		_, _ = w.Write([]byte(`{}`))
	})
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
		"backfill_schedule", "cancel_backfill", "cancel_replay_batch", "cancel_test_run", "cancel_workflow",
		"compare_test_runs", "create_data_model_from_sql", "delete_package", "delete_schema", "disable_schema", "enable_schema", "get_ai_spend", "get_data_model", "get_package", "get_replay_batch",
		"get_schema", "get_test_run", "get_test_set", "get_workflow", "get_workflow_result", "get_workflow_trace",
		"list_awakeables", "list_backfills", "list_data_models", "list_data_tables", "list_packages",
		"list_schedule_runs", "list_schedules", "list_schemas", "list_test_results", "list_test_runs",
		"list_test_sets", "list_workflows", "pause_schedule", "query_data_table", "replay_workflow",
		"replay_workflows", "resolve_awakeable", "resolve_by_key", "resume_schedule", "retry_workflow", "run_test_set",
		"save_test_examples", "save_test_set", "trigger_workflow", "upsert_data_model", "upsert_data_table",
		"upsert_schema", "validate_schema",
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
		{
			tool:   "upsert_data_table",
			args:   map[string]any{"name": "products", "dataModel": "product", "table": "sales.products", "key": []any{"code"}, "credential": "erp"},
			method: http.MethodPut, path: "/v1/data-tables/products",
			body: map[string]any{"dataModel": "product", "table": "sales.products", "key": []any{"code"}, "credential": "erp"},
		},
		{
			tool:   "query_data_table",
			args:   map[string]any{"table": "products", "where": map[string]any{"code": map[string]any{"startsWith": "84"}}, "sort": []any{map[string]any{"field": "code"}}, "limit": 5},
			method: http.MethodPost, path: "/v1/data-tables/products/query",
			body: map[string]any{"where": map[string]any{"code": map[string]any{"startsWith": "84"}}, "sort": []any{map[string]any{"field": "code"}}, "limit": float64(5)},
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

func TestNewHandler_UpsertSchemaTakesTypedWorkflows(t *testing.T) {
	api := &fakeAPI{}
	session := connect(t, api.handler())
	schema := map[string]any{
		"id": "s1", "name": "s1",
		"nodes": []any{map[string]any{"id": "a", "function": "f"}, map[string]any{"id": "b", "function": "f"}},
		"edges": []any{map[string]any{"id": "e", "from": "a", "to": "b"}},
		"input": map[string]any{"schema": map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"type": "integer"}}}},
		"triggerConfig": map[string]any{"type": "webhook", "webhook": map[string]any{
			"path": "/x", "reply": map[string]any{"wait": "10s"},
			"request": map[string]any{"query": map[string]any{"schema": map[string]any{"type": "object"}}},
		}},
	}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "upsert_schema", Arguments: map[string]any{"schemaId": "s1", "schema": schema},
	})

	require.NoError(t, err)
	require.False(t, res.IsError, textOf(t, res))
	call := api.lastCall(t)
	assert.Equal(t, schema["input"], call.body["input"])
}

func TestNewHandler_RunToolsCallTheAPI(t *testing.T) {
	tests := []struct {
		name string
		tool string
		args map[string]any
		want apiCall
	}{
		{
			name: "list without filters", tool: "list_workflows", args: map[string]any{},
			want: apiCall{method: http.MethodGet, path: "/v1/workflows"},
		},
		{
			name: "list with filters", tool: "list_workflows",
			args: map[string]any{"schemaId": "a&b", "status": "error", "from": "2026-12-24T00:00:00-03:00", "page": 2, "size": 10,
				"environment": "staging", "parentId": "wf-1", "metadata": map[string]any{"client": "a c"}},
			want: apiCall{
				method: http.MethodGet, path: "/v1/workflows",
				query: "environment=staging&from=2026-12-24T00%3A00%3A00-03%3A00&meta.client=a+c&page=2&parentId=wf-1&schemaId=a%26b&size=10&status=error",
			},
		},
		{
			name: "AI spend", tool: "get_ai_spend",
			args: map[string]any{"from": "2026-12-01", "groupBy": "day", "metadata": map[string]any{"client": "a c"}, "limit": 5},
			want: apiCall{
				method: http.MethodGet, path: "/v1/ai/spend", query: "from=2026-12-01&groupBy=day&limit=5&meta.client=a+c",
			},
		},
		{
			name: "cancel", tool: "cancel_workflow", args: map[string]any{"workflowId": "wf-1", "reason": "wrong input"},
			want: apiCall{method: http.MethodPost, path: "/v1/workflows/wf-1/cancel", body: map[string]any{"reason": "wrong input"}},
		},
		{
			name: "retry the last failed step", tool: "retry_workflow", args: map[string]any{"workflowId": "wf-1"},
			want: apiCall{method: http.MethodPost, path: "/v1/workflows/wf-1/retry", body: map[string]any{}},
		},
		{
			name: "retry a chosen step", tool: "retry_workflow", args: map[string]any{"workflowId": "wf-1", "execId": "e-1"},
			want: apiCall{
				method: http.MethodPost, path: "/v1/workflows/wf-1/retry",
				body: map[string]any{"execId": "e-1"},
			},
		},
		{
			name: "retry from the start", tool: "retry_workflow", args: map[string]any{"workflowId": "wf-1", "strategy": "from-scratch"},
			want: apiCall{
				method: http.MethodPost, path: "/v1/workflows/wf-1/retry",
				body: map[string]any{"strategy": "from-scratch"},
			},
		},
		{
			name: "replay from a step", tool: "replay_workflow",
			args: map[string]any{"workflowId": "wf-1", "fromNode": "tax", "input": map[string]any{"rate": 2.0}, "keepResults": []any{"mail"}, "dryRun": true},
			want: apiCall{
				method: http.MethodPost, path: "/v1/workflows/wf-1/replay",
				body: map[string]any{"fromNode": "tax", "input": map[string]any{"rate": 2.0}, "keepResults": []any{"mail"}, "dryRun": true},
			},
		},
		{
			name: "replay a period", tool: "replay_workflows",
			args: map[string]any{"schemaId": "s1", "status": "error", "from": "2026-12-17T00:00:00Z", "fromFailed": true},
			want: apiCall{
				method: http.MethodPost, path: "/v1/replays",
				body: map[string]any{"schemaId": "s1", "status": "error", "from": "2026-12-17T00:00:00Z", "fromFailed": true},
			},
		},
		{
			name: "read a batch of replays", tool: "get_replay_batch", args: map[string]any{"batchId": "b-1", "after": 100},
			want: apiCall{method: http.MethodGet, path: "/v1/replays/b-1", query: "after=100"},
		},
		{
			name: "cancel a batch of replays", tool: "cancel_replay_batch", args: map[string]any{"batchId": "b-1"},
			want: apiCall{method: http.MethodPost, path: "/v1/replays/b-1/cancel"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			session := connect(t, api.handler())

			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tt.tool, Arguments: tt.args})

			require.NoError(t, err)
			require.False(t, res.IsError, textOf(t, res))
			tt.want.authz = testAuthz
			assert.Equal(t, tt.want, api.lastCall(t))
		})
	}
}

func TestNewHandler_ListWorkflowsRefusesWhatTheSchemaRulesOut(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"unknown status": {"status": "failed"},
		"page too large": {"size": 51},
	} {
		t.Run(name, func(t *testing.T) {
			api := &fakeAPI{}
			session := connect(t, api.handler())

			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_workflows", Arguments: args})

			if err == nil {
				assert.True(t, res.IsError)
			}
			assert.Empty(t, api.calls)
		})
	}
}

func TestNewHandler_RunToolsTellClientsWhatTheyDo(t *testing.T) {
	session := connect(t, (&fakeAPI{}).handler())

	res, err := session.ListTools(context.Background(), nil)

	require.NoError(t, err)
	hints := map[string]*mcp.ToolAnnotations{}
	for _, tool := range res.Tools {
		hints[tool.Name] = tool.Annotations
	}
	assert.True(t, hints["list_workflows"].ReadOnlyHint)
	assert.False(t, hints["cancel_workflow"].ReadOnlyHint)
	assert.True(t, *hints["cancel_workflow"].DestructiveHint)
	assert.False(t, hints["retry_workflow"].ReadOnlyHint)
	assert.False(t, hints["replay_workflows"].ReadOnlyHint)
	assert.True(t, hints["get_replay_batch"].ReadOnlyHint)
	assert.True(t, *hints["cancel_replay_batch"].DestructiveHint)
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

func TestNewHandler_DeletePackageCallsTheAPI(t *testing.T) {
	api := &fakeAPI{}
	session := connect(t, api.handler())

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "delete_package", Arguments: map[string]any{"packageId": "acme/erp"}})

	require.NoError(t, err)
	require.False(t, res.IsError, textOf(t, res))
	assert.Equal(t, apiCall{method: http.MethodDelete, path: "/v1/packages/acme/erp", authz: testAuthz}, api.lastCall(t))
}
