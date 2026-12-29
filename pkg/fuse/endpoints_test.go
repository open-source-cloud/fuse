package fuse_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// TestClient_Endpoints checks that every SDK method calls the right route with the right body.
func TestClient_Endpoints(t *testing.T) {
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		call     func(c *fuse.Client) error
		method   string
		path     string
		query    string
		wantBody string // JSON the engine must receive; empty means no body
		status   int
		respBody string
	}{
		{
			name: "TriggerWorkflow",
			call: func(c *fuse.Client) error {
				_, err := c.TriggerWorkflow(context.Background(), fuse.TriggerWorkflowRequest{SchemaID: "orders", IdempotencyKey: "k1", Environment: "staging"})
				return err
			},
			method: http.MethodPost, path: "/v1/workflows/trigger",
			wantBody: `{"schemaID":"orders","idempotencyKey":"k1","environment":"staging"}`,
		},
		{
			name: "TriggerWebhook",
			call: func(c *fuse.Client) error {
				_, err := c.TriggerWebhook(context.Background(), "/github/push", map[string]any{"ref": "main"})
				return err
			},
			method: http.MethodPost, path: "/v1/hooks/github/push", wantBody: `{"ref":"main"}`,
		},
		{
			name:   "GetWorkflow",
			call:   func(c *fuse.Client) error { _, err := c.GetWorkflow(context.Background(), "wf-1"); return err },
			method: http.MethodGet, path: "/v1/workflows/wf-1",
		},
		{
			name: "GetWorkflowResult",
			call: func(c *fuse.Client) error {
				_, err := c.GetWorkflowResult(context.Background(), "wf-1", 0)
				return err
			},
			method: http.MethodGet, path: "/v1/workflows/wf-1/result",
		},
		{
			name: "CancelWorkflow",
			call: func(c *fuse.Client) error {
				_, err := c.CancelWorkflow(context.Background(), "wf-1", "user asked")
				return err
			},
			method: http.MethodPost, path: "/v1/workflows/wf-1/cancel", wantBody: `{"reason":"user asked"}`,
		},
		{
			name: "CancelWorkflowWithoutUndo",
			call: func(c *fuse.Client) error {
				_, err := c.CancelWorkflowWithoutUndo(context.Background(), "wf-1", "user asked")
				return err
			},
			method: http.MethodPost, path: "/v1/workflows/wf-1/cancel", wantBody: `{"reason":"user asked","skipUndo":true}`,
		},
		{
			name: "TakeWorkerTasks",
			call: func(c *fuse.Client) error {
				_, err := c.TakeWorkerTasks(context.Background(), fuse.TakeWorkerTasksRequest{PackageID: "acme/erp", Max: 2, Wait: "5s"})
				return err
			},
			method: http.MethodPost, path: "/v1/worker/take", wantBody: `{"packageId":"acme/erp","max":2,"wait":"5s"}`,
		},
		{
			name: "HeartbeatWorkerTask",
			call: func(c *fuse.Client) error {
				_, err := c.HeartbeatWorkerTask(context.Background(), "42", fuse.WorkerHeartbeatRequest{LeaseToken: "l"})
				return err
			},
			method: http.MethodPost, path: "/v1/worker/tasks/42/heartbeat", wantBody: `{"leaseToken":"l"}`,
		},
		{
			name: "SendWorkerResult",
			call: func(c *fuse.Client) error {
				return c.SendWorkerResult(context.Background(), "42", fuse.WorkerResultRequest{LeaseToken: "l", Data: map[string]any{"ok": true}})
			},
			method: http.MethodPost, path: "/v1/worker/tasks/42/result", wantBody: `{"leaseToken":"l","data":{"ok":true}}`,
		},
		{
			name: "ReleaseWorkerTask",
			call: func(c *fuse.Client) error {
				return c.ReleaseWorkerTask(context.Background(), "42", fuse.WorkerReleaseRequest{LeaseToken: "l"})
			},
			method: http.MethodPost, path: "/v1/worker/tasks/42/release", wantBody: `{"leaseToken":"l"}`,
		},
		{
			name: "RetryWorkflow",
			call: func(c *fuse.Client) error {
				_, err := c.RetryWorkflow(context.Background(), "wf-1", fuse.RetryWorkflowRequest{Strategy: fuse.RetryFromScratch})
				return err
			},
			method: http.MethodPost, path: "/v1/workflows/wf-1/retry", wantBody: `{"strategy":"from-scratch"}`,
			status: http.StatusAccepted,
		},
		{
			name: "RetryNode",
			call: func(c *fuse.Client) error {
				_, err := c.RetryNode(context.Background(), "wf-1", "exec-9")
				return err
			},
			method: http.MethodPost, path: "/v1/workflows/wf-1/retry-node", wantBody: `{"execId":"exec-9"}`,
		},
		{
			name: "ReplayWorkflow",
			call: func(c *fuse.Client) error {
				_, err := c.ReplayWorkflow(context.Background(), "wf-1", fuse.ReplayWorkflowRequest{
					ReplayOptions: fuse.ReplayOptions{FromNode: "tax", Input: map[string]any{"rate": 2}, KeepResults: []string{"email"}, Version: fuse.ReplayVersionOriginal},
				})
				return err
			},
			method: http.MethodPost, path: "/v1/workflows/wf-1/replay",
			wantBody: `{"fromNode":"tax","input":{"rate":2},"keepResults":["email"],"version":"original"}`,
			status:   http.StatusAccepted,
		},
		{
			name: "CreateReplayBatch",
			call: func(c *fuse.Client) error {
				_, err := c.CreateReplayBatch(context.Background(), fuse.ReplayBatchRequest{
					ReplayOptions: fuse.ReplayOptions{FromFailed: true}, SchemaID: "orders", Status: fuse.StateError, From: from,
				})
				return err
			},
			method: http.MethodPost, path: "/v1/replays",
			wantBody: `{"fromFailed":true,"schemaId":"orders","status":"error","from":"2026-12-01T00:00:00Z"}`,
			status:   http.StatusAccepted,
		},
		{
			name:   "GetReplayBatch",
			call:   func(c *fuse.Client) error { _, err := c.GetReplayBatch(context.Background(), "b-1", 100); return err },
			method: http.MethodGet, path: "/v1/replays/b-1", query: "after=100",
		},
		{
			name:   "CancelReplayBatch",
			call:   func(c *fuse.Client) error { _, err := c.CancelReplayBatch(context.Background(), "b-1"); return err },
			method: http.MethodPost, path: "/v1/replays/b-1/cancel",
		},
		{
			name: "SendAsyncResult",
			call: func(c *fuse.Client) error {
				_, err := c.SendAsyncResult(context.Background(), "wf-1", "exec-9", fuse.FunctionOutput{Status: fuse.OutputSuccess, Data: map[string]any{"ok": true}})
				return err
			},
			method: http.MethodPost, path: "/v1/workflows/wf-1/execs/exec-9",
			wantBody: `{"result":{"status":"success","data":{"ok":true}}}`,
		},
		{
			name:   "ListAwakeables",
			call:   func(c *fuse.Client) error { _, err := c.ListAwakeables(context.Background(), "wf-1"); return err },
			method: http.MethodGet, path: "/v1/workflows/wf-1/awakeables",
		},
		{
			name: "ResolveAwakeable",
			call: func(c *fuse.Client) error {
				_, err := c.ResolveAwakeable(context.Background(), "awk-1", map[string]any{"approved": true})
				return err
			},
			method: http.MethodPost, path: "/v1/awakeables/awk-1/resolve", wantBody: `{"data":{"approved":true}}`,
		},
		{
			name: "ResolveByKey",
			call: func(c *fuse.Client) error {
				_, err := c.ResolveByKey(context.Background(), fuse.ResolveByKeyRequest{Key: "order:1", Data: map[string]any{"paid": true}})
				return err
			},
			method: http.MethodPost, path: "/v1/awakeables/resolve", wantBody: `{"key":"order:1","data":{"paid":true}}`,
		},
		{
			name:   "ListApprovals",
			call:   func(c *fuse.Client) error { _, err := c.ListApprovals(context.Background(), "wf-1"); return err },
			method: http.MethodGet, path: "/v1/workflows/wf-1/approvals",
		},
		{
			name:   "GetWorkflowTrace",
			call:   func(c *fuse.Client) error { _, err := c.GetWorkflowTrace(context.Background(), "wf-1"); return err },
			method: http.MethodGet, path: "/v1/workflows/wf-1/trace",
		},
		{
			name:   "GetWorkflowSnapshot",
			call:   func(c *fuse.Client) error { _, err := c.GetWorkflowSnapshot(context.Background(), "wf-1"); return err },
			method: http.MethodGet, path: "/v1/workflows/wf-1/snapshot",
		},
		{
			name: "GetWorkflowSnapshotWithoutData",
			call: func(c *fuse.Client) error {
				_, err := c.GetWorkflowSnapshotWithoutData(context.Background(), "wf-1")
				return err
			},
			method: http.MethodGet, path: "/v1/workflows/wf-1/snapshot", query: "data=false",
		},
		{
			name: "ListWorkflows",
			call: func(c *fuse.Client) error {
				_, err := c.ListWorkflows(context.Background(), fuse.ListWorkflowsOptions{
					SchemaID:              "orders",
					ListExecutionsOptions: fuse.ListExecutionsOptions{Page: 2, Status: fuse.StateError, From: from, ParentID: "wf-1"},
				})
				return err
			},
			method: http.MethodGet, path: "/v1/workflows",
			query: "from=2026-12-01T00%3A00%3A00Z&page=2&parentId=wf-1&schemaId=orders&status=error",
		},
		{
			name: "AISpend",
			call: func(c *fuse.Client) error {
				_, err := c.AISpend(context.Background(), fuse.AISpendOptions{From: "2026-12-01", GroupBy: "day", MetadataName: "client", MetadataValue: "a c", Limit: 5})
				return err
			},
			method: http.MethodGet, path: "/v1/ai/spend",
			query: "from=2026-12-01&groupBy=day&limit=5&meta.client=a+c",
		},
		{
			name: "ListExecutions with filters",
			call: func(c *fuse.Client) error {
				_, err := c.ListExecutions(context.Background(), "orders", fuse.ListExecutionsOptions{Page: 2, Size: 50, Status: fuse.StateError, From: from})
				return err
			},
			method: http.MethodGet, path: "/v1/schemas/orders/executions",
			query: "from=2026-12-01T00%3A00%3A00Z&page=2&size=50&status=error",
		},
		{
			name: "ListExecutions without filters",
			call: func(c *fuse.Client) error {
				_, err := c.ListExecutions(context.Background(), "orders", fuse.ListExecutionsOptions{})
				return err
			},
			method: http.MethodGet, path: "/v1/schemas/orders/executions",
		},
		{
			name: "ListSchemaTraces",
			call: func(c *fuse.Client) error {
				_, err := c.ListSchemaTraces(context.Background(), "orders", fuse.ListTracesOptions{Limit: 10, Offset: 20, Since: from})
				return err
			},
			method: http.MethodGet, path: "/v1/schemas/orders/traces",
			query: "limit=10&offset=20&since=2026-12-01T00%3A00%3A00Z",
		},
		{
			name:   "ListSchedules",
			call:   func(c *fuse.Client) error { _, err := c.ListSchedules(context.Background()); return err },
			method: http.MethodGet, path: "/v1/schedules",
		},
		{
			name:   "GetSchedule",
			call:   func(c *fuse.Client) error { _, err := c.GetSchedule(context.Background(), "orders"); return err },
			method: http.MethodGet, path: "/v1/schemas/orders/schedule",
		},
		{
			name: "PauseSchedule",
			call: func(c *fuse.Client) error {
				_, err := c.PauseSchedule(context.Background(), "orders", "holiday")
				return err
			},
			method: http.MethodPost, path: "/v1/schemas/orders/schedule/pause", wantBody: `{"reason":"holiday"}`,
		},
		{
			name: "ResumeSchedule",
			call: func(c *fuse.Client) error {
				_, err := c.ResumeSchedule(context.Background(), "orders", true)
				return err
			},
			method: http.MethodPost, path: "/v1/schemas/orders/schedule/resume", wantBody: `{"runMissed":true}`,
		},
		{
			name: "ListScheduleRuns",
			call: func(c *fuse.Client) error {
				_, err := c.ListScheduleRuns(context.Background(), "orders", fuse.ListScheduleRunsOptions{Page: 2, Size: 50})
				return err
			},
			method: http.MethodGet, path: "/v1/schemas/orders/schedule/runs", query: "page=2&size=50",
		},
		{
			name: "CreateBackfill",
			call: func(c *fuse.Client) error {
				_, err := c.CreateBackfill(context.Background(), "orders", fuse.CreateBackfillRequest{From: "2026-12-01", To: "2026-12-23", Concurrency: 2})
				return err
			},
			method: http.MethodPost, path: "/v1/schemas/orders/schedule/backfills",
			wantBody: `{"from":"2026-12-01","to":"2026-12-23","concurrency":2}`, status: http.StatusAccepted,
		},
		{
			name:   "ListBackfills",
			call:   func(c *fuse.Client) error { _, err := c.ListBackfills(context.Background(), "orders"); return err },
			method: http.MethodGet, path: "/v1/schemas/orders/schedule/backfills",
		},
		{
			name: "CancelBackfill",
			call: func(c *fuse.Client) error {
				_, err := c.CancelBackfill(context.Background(), "orders", "b-1")
				return err
			},
			method: http.MethodPost, path: "/v1/schemas/orders/schedule/backfills/b-1/cancel",
		},
		{
			name: "UpsertSchema fills the ID",
			call: func(c *fuse.Client) error {
				_, err := c.UpsertSchema(context.Background(), "orders", fuse.Schema{Name: "Orders", Nodes: []fuse.Node{{ID: "a", Function: "fuse/pkg/debug/nil"}}, Edges: []fuse.Edge{}})
				return err
			},
			method: http.MethodPut, path: "/v1/schemas/orders",
			wantBody: `{"id":"orders","name":"Orders","nodes":[{"id":"a","function":"fuse/pkg/debug/nil"}],"edges":[]}`,
		},
		{
			name: "UpsertSchemaJSON",
			call: func(c *fuse.Client) error {
				_, err := c.UpsertSchemaJSON(context.Background(), "orders", json.RawMessage(`{"id":"orders","name":"Orders","nodes":[],"edges":[]}`))
				return err
			},
			method: http.MethodPut, path: "/v1/schemas/orders",
			wantBody: `{"id":"orders","name":"Orders","nodes":[],"edges":[]}`,
		},
		{
			name: "UpsertSchemaJSONWithComment",
			call: func(c *fuse.Client) error {
				_, err := c.UpsertSchemaJSONWithComment(context.Background(), "orders", json.RawMessage(`{"id":"orders"}`), "commit 1 & 2")
				return err
			},
			method: http.MethodPut, path: "/v1/schemas/orders", query: "comment=commit+1+%26+2",
			wantBody: `{"id":"orders"}`,
		},
		{
			name:   "GetSchemaJSON",
			call:   func(c *fuse.Client) error { _, err := c.GetSchemaJSON(context.Background(), "orders"); return err },
			method: http.MethodGet, path: "/v1/schemas/orders",
		},
		{
			name: "ValidateSchema",
			call: func(c *fuse.Client) error {
				_, err := c.ValidateSchema(context.Background(), "orders", fuse.Schema{ID: "orders", Name: "Orders"})
				return err
			},
			method: http.MethodPost, path: "/v1/schemas/orders/validate",
			wantBody: `{"id":"orders","name":"Orders","nodes":null,"edges":null}`,
		},
		{
			name: "ValidateSchemaJSON",
			call: func(c *fuse.Client) error {
				_, err := c.ValidateSchemaJSON(context.Background(), "orders", json.RawMessage(`{"nodes":"none"}`))
				return err
			},
			method: http.MethodPost, path: "/v1/schemas/orders/validate", wantBody: `{"nodes":"none"}`,
		},
		{
			name:   "GetSchema",
			call:   func(c *fuse.Client) error { _, err := c.GetSchema(context.Background(), "orders"); return err },
			method: http.MethodGet, path: "/v1/schemas/orders",
		},
		{
			name: "DisableSchema",
			call: func(c *fuse.Client) error {
				_, err := c.DisableSchema(context.Background(), "orders", "holiday")
				return err
			},
			method: http.MethodPost, path: "/v1/schemas/orders/disable", wantBody: `{"reason":"holiday"}`,
		},
		{
			name:   "EnableSchema",
			call:   func(c *fuse.Client) error { _, err := c.EnableSchema(context.Background(), "orders"); return err },
			method: http.MethodPost, path: "/v1/schemas/orders/enable",
		},
		{
			name: "DeleteSchema",
			call: func(c *fuse.Client) error {
				_, err := c.DeleteSchema(context.Background(), "orders", false)
				return err
			},
			method: http.MethodDelete, path: "/v1/schemas/orders",
		},
		{
			name: "DeleteSchema with force",
			call: func(c *fuse.Client) error {
				_, err := c.DeleteSchema(context.Background(), "orders", true)
				return err
			},
			method: http.MethodDelete, path: "/v1/schemas/orders", query: "force=true",
		},
		{
			name:   "ListSchemas",
			call:   func(c *fuse.Client) error { _, err := c.ListSchemas(context.Background()); return err },
			method: http.MethodGet, path: "/v1/schemas",
		},
		{
			name:   "ListSchemaVersions",
			call:   func(c *fuse.Client) error { _, err := c.ListSchemaVersions(context.Background(), "orders"); return err },
			method: http.MethodGet, path: "/v1/schemas/orders/versions",
		},
		{
			name: "GetSchemaVersion",
			call: func(c *fuse.Client) error {
				_, err := c.GetSchemaVersion(context.Background(), "orders", 3)
				return err
			},
			method: http.MethodGet, path: "/v1/schemas/orders/versions/3",
		},
		{
			name: "ActivateSchemaVersion",
			call: func(c *fuse.Client) error {
				_, err := c.ActivateSchemaVersion(context.Background(), "orders", 2)
				return err
			},
			method: http.MethodPost, path: "/v1/schemas/orders/versions/2/activate",
		},
		{
			name: "RollbackSchema",
			call: func(c *fuse.Client) error {
				_, err := c.RollbackSchema(context.Background(), "orders", fuse.RollbackSchemaRequest{Version: 1, Comment: "bad deploy"})
				return err
			},
			method: http.MethodPost, path: "/v1/schemas/orders/rollback", wantBody: `{"version":1,"comment":"bad deploy"}`,
		},
		{
			name: "RegisterPackage fills the ID",
			call: func(c *fuse.Client) error {
				_, err := c.RegisterPackage(context.Background(), "acme", fuse.Package{Functions: []fuse.Function{}})
				return err
			},
			method: http.MethodPut, path: "/v1/packages/acme", wantBody: `{"id":"acme","functions":[]}`,
		},
		{
			name:   "GetPackage",
			call:   func(c *fuse.Client) error { _, err := c.GetPackage(context.Background(), "acme"); return err },
			method: http.MethodGet, path: "/v1/packages/acme",
		},
		{
			name:   "DeletePackage",
			call:   func(c *fuse.Client) error { _, err := c.DeletePackage(context.Background(), "acme"); return err },
			method: http.MethodDelete, path: "/v1/packages/acme",
		},
		{
			name:   "ListPackages",
			call:   func(c *fuse.Client) error { _, err := c.ListPackages(context.Background()); return err },
			method: http.MethodGet, path: "/v1/packages",
		},
		{
			name: "ImportOpenAPI",
			call: func(c *fuse.Client) error {
				_, err := c.ImportOpenAPI(context.Background(), fuse.ImportOpenAPIRequest{SpecURL: "https://api.example.com/openapi.yaml", DryRun: true})
				return err
			},
			method: http.MethodPost, path: "/v1/packages/openapi", wantBody: `{"specUrl":"https://api.example.com/openapi.yaml","dryRun":true}`,
		},
		{
			name:   "ListEnvironments",
			call:   func(c *fuse.Client) error { _, err := c.ListEnvironments(context.Background()); return err },
			method: http.MethodGet, path: "/v1/environments",
		},
		{
			name:   "GetEnvironment",
			call:   func(c *fuse.Client) error { _, err := c.GetEnvironment(context.Background(), "staging"); return err },
			method: http.MethodGet, path: "/v1/environments/staging",
		},
		{
			name: "UpsertEnvironment fills the name",
			call: func(c *fuse.Client) error {
				_, err := c.UpsertEnvironment(context.Background(), "staging", fuse.Environment{Description: "Staging"})
				return err
			},
			method: http.MethodPut, path: "/v1/environments/staging", wantBody: `{"name":"staging","description":"Staging"}`,
		},
		{
			name:   "DeleteEnvironment",
			call:   func(c *fuse.Client) error { return c.DeleteEnvironment(context.Background(), "staging") },
			method: http.MethodDelete, path: "/v1/environments/staging",
			status: http.StatusNoContent, respBody: "null",
		},
		{
			name:   "ListCredentials",
			call:   func(c *fuse.Client) error { _, err := c.ListCredentials(context.Background()); return err },
			method: http.MethodGet, path: "/v1/credentials",
		},
		{
			name:   "GetCredential",
			call:   func(c *fuse.Client) error { _, err := c.GetCredential(context.Background(), "openai"); return err },
			method: http.MethodGet, path: "/v1/credentials/openai",
		},
		{
			name: "UpsertCredential with environment",
			call: func(c *fuse.Client) error {
				_, err := c.UpsertCredential(context.Background(), "openai", "production", fuse.UpsertCredentialRequest{Type: "openai", Fields: map[string]string{"apiKey": "sk-1"}})
				return err
			},
			method: http.MethodPut, path: "/v1/credentials/openai", query: "environment=production",
			wantBody: `{"type":"openai","fields":{"apiKey":"sk-1"}}`,
		},
		{
			name:   "DeleteCredential without environment",
			call:   func(c *fuse.Client) error { return c.DeleteCredential(context.Background(), "openai", "") },
			method: http.MethodDelete, path: "/v1/credentials/openai",
			status: http.StatusNoContent,
		},
		{
			name:   "ListAPIKeys",
			call:   func(c *fuse.Client) error { _, err := c.ListAPIKeys(context.Background()); return err },
			method: http.MethodGet, path: "/v1/api-keys",
		},
		{
			name: "CreateAPIKey",
			call: func(c *fuse.Client) error {
				_, err := c.CreateAPIKey(context.Background(), fuse.CreateAPIKeyRequest{Name: "ci", Scopes: []string{fuse.ScopeRead}, ExpiresAt: &from})
				return err
			},
			method: http.MethodPost, path: "/v1/api-keys",
			wantBody: `{"name":"ci","scopes":["read"],"expiresAt":"2026-12-01T00:00:00Z"}`,
			status:   http.StatusCreated,
		},
		{
			name:   "GetAPIKey",
			call:   func(c *fuse.Client) error { _, err := c.GetAPIKey(context.Background(), "3f9a"); return err },
			method: http.MethodGet, path: "/v1/api-keys/3f9a",
		},
		{
			name:   "RevokeAPIKey",
			call:   func(c *fuse.Client) error { return c.RevokeAPIKey(context.Background(), "3f9a") },
			method: http.MethodDelete, path: "/v1/api-keys/3f9a",
			status: http.StatusNoContent,
		},
		{
			name:   "Health",
			call:   func(c *fuse.Client) error { _, err := c.Health(context.Background()); return err },
			method: http.MethodGet, path: "/health",
		},
		{
			name:   "Ready",
			call:   func(c *fuse.Client) error { _, err := c.Ready(context.Background()); return err },
			method: http.MethodGet, path: "/readyz",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			status := tt.status
			if status == 0 {
				status = http.StatusOK
			}
			respBody := tt.respBody
			if respBody == "" && status != http.StatusNoContent {
				respBody = `{}`
			}
			srv, rec := newFakeEngine(t, status, respBody)
			c := newTestClient(t, srv.URL)

			// Act
			err := tt.call(c)

			// Assert
			require.NoError(t, err)
			assert.Equal(t, tt.method, rec.Method)
			assert.Equal(t, tt.path, rec.Path)
			assert.Equal(t, tt.query, rec.Query)
			if tt.wantBody == "" {
				assert.Empty(t, rec.Body)
			} else {
				assert.JSONEq(t, tt.wantBody, string(rec.Body))
				assert.Equal(t, "application/json", rec.Header.Get("Content-Type"))
			}
		})
	}
}

func TestClient_RequiredArguments(t *testing.T) {
	c := newTestClient(t, "http://127.0.0.1:1")
	ctx := context.Background()
	tests := []struct {
		name string
		call func() error
	}{
		{name: "TriggerWorkflow", call: func() error { _, err := c.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{}); return err }},
		{name: "TriggerWebhook", call: func() error { _, err := c.TriggerWebhook(ctx, "/", nil); return err }},
		{name: "UpsertSchema", call: func() error { _, err := c.UpsertSchema(ctx, "", fuse.Schema{}); return err }},
		{name: "UpsertSchemaJSON empty id", call: func() error { _, err := c.UpsertSchemaJSON(ctx, "", json.RawMessage(`{}`)); return err }},
		{name: "UpsertSchemaJSON invalid", call: func() error { _, err := c.UpsertSchemaJSON(ctx, "a", json.RawMessage(`{`)); return err }},
		{name: "ValidateSchema empty id", call: func() error { _, err := c.ValidateSchema(ctx, "", fuse.Schema{}); return err }},
		{name: "ValidateSchemaJSON invalid", call: func() error { _, err := c.ValidateSchemaJSON(ctx, "a", json.RawMessage(`{`)); return err }},
		{name: "RegisterPackage", call: func() error { _, err := c.RegisterPackage(ctx, "", fuse.Package{}); return err }},
		{name: "UpsertEnvironment", call: func() error { _, err := c.UpsertEnvironment(ctx, "", fuse.Environment{}); return err }},
		{name: "CreateAPIKey", call: func() error { _, err := c.CreateAPIKey(ctx, fuse.CreateAPIKeyRequest{}); return err }},
		{name: "UpsertCredential", call: func() error {
			_, err := c.UpsertCredential(ctx, "", "", fuse.UpsertCredentialRequest{})
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call()
			require.Error(t, err)
			assert.Zero(t, fuse.StatusCode(err), "validation fails before any request")
		})
	}
}

func TestTriggerWorkflow_DecodesResponse(t *testing.T) {
	// Arrange
	srv, _ := newFakeEngine(t, http.StatusOK, `{"schemaId":"orders","workflowId":"wf-1","code":"OK","deduplicated":true,"environment":"staging"}`)
	c := newTestClient(t, srv.URL)

	// Act
	out, err := c.TriggerWorkflow(context.Background(), fuse.TriggerWorkflowRequest{SchemaID: "orders"})

	// Assert
	require.NoError(t, err)
	assert.Equal(t, &fuse.TriggerWorkflowResponse{SchemaID: "orders", WorkflowID: "wf-1", Code: "OK", Deduplicated: true, Environment: "staging"}, out)
}

func TestReady_NotReadyReturnsChecksAndError(t *testing.T) {
	// Arrange
	srv, _ := newFakeEngine(t, http.StatusServiceUnavailable, `{"status":"not_ready","checks":{"database":"connection refused"}}`)
	c := newTestClient(t, srv.URL)

	// Act
	out, err := c.Ready(context.Background())

	// Assert
	require.Error(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, fuse.StatusCode(err))
	require.NotNil(t, out)
	assert.Equal(t, "not_ready", out.Status)
	assert.Equal(t, "connection refused", out.Checks["database"])
}

func TestIsTerminalState(t *testing.T) {
	tests := map[string]bool{
		fuse.StateUntriggered: false,
		fuse.StateRunning:     false,
		fuse.StateSleeping:    false,
		fuse.StateFinished:    true,
		fuse.StateError:       true,
		fuse.StateCancelled:   true,
	}
	for state, want := range tests {
		t.Run(state, func(t *testing.T) {
			assert.Equal(t, want, fuse.IsTerminalState(state))
		})
	}
}

func TestCreateAPIKey_DecodesPlaintextKey(t *testing.T) {
	// Arrange
	srv, _ := newFakeEngine(t, http.StatusCreated, `{"id":"3f9a","name":"ci","scopes":["read"],"createdAt":"2026-12-01T00:00:00Z","key":"fuse_3f9a_secret"}`)
	c := newTestClient(t, srv.URL)

	// Act
	out, err := c.CreateAPIKey(context.Background(), fuse.CreateAPIKeyRequest{Name: "ci", Scopes: []string{fuse.ScopeRead}})

	// Assert
	require.NoError(t, err)
	assert.Equal(t, "3f9a", out.ID)
	assert.Equal(t, []string{fuse.ScopeRead}, out.Scopes)
	assert.Equal(t, "fuse_3f9a_secret", out.Key)
}
