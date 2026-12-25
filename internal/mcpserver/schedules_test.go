package mcpserver_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewHandler_ScheduleToolsCallTheAPI(t *testing.T) {
	const base = "/v1/schemas/daily/schedule"
	tests := []struct {
		name string
		tool string
		args map[string]any
		want apiCall
	}{
		{"list", "list_schedules", map[string]any{}, apiCall{method: http.MethodGet, path: "/v1/schedules"}},
		{"runs", "list_schedule_runs", map[string]any{"schemaId": "daily"}, apiCall{method: http.MethodGet, path: base + "/runs"}},
		{
			"a page of runs", "list_schedule_runs", map[string]any{"schemaId": "daily", "page": 2, "size": 50},
			apiCall{method: http.MethodGet, path: base + "/runs", query: "page=2&size=50"},
		},
		{
			"pause", "pause_schedule", map[string]any{"schemaId": "daily", "reason": "maintenance"},
			apiCall{method: http.MethodPost, path: base + "/pause", body: map[string]any{"reason": "maintenance"}},
		},
		{
			"resume", "resume_schedule", map[string]any{"schemaId": "daily"},
			apiCall{method: http.MethodPost, path: base + "/resume", body: map[string]any{}},
		},
		{
			"resume and run what was missed", "resume_schedule", map[string]any{"schemaId": "daily", "runMissed": true},
			apiCall{method: http.MethodPost, path: base + "/resume", body: map[string]any{"runMissed": true}},
		},
		{
			"one day", "backfill_schedule", map[string]any{"schemaId": "daily", "from": "2026-12-01"},
			apiCall{method: http.MethodPost, path: base + "/backfills", body: map[string]any{"from": "2026-12-01"}},
		},
		{
			"a period", "backfill_schedule",
			map[string]any{"schemaId": "daily", "from": "2026-12-01", "to": "2026-12-23", "rerun": true, "concurrency": 3},
			apiCall{
				method: http.MethodPost, path: base + "/backfills",
				body: map[string]any{"from": "2026-12-01", "to": "2026-12-23", "rerun": true, "concurrency": 3.0},
			},
		},
		{"backfills", "list_backfills", map[string]any{"schemaId": "daily"}, apiCall{method: http.MethodGet, path: base + "/backfills"}},
		{
			"cancel a backfill", "cancel_backfill", map[string]any{"schemaId": "daily", "backfillId": "b-1"},
			apiCall{method: http.MethodPost, path: base + "/backfills/b-1/cancel"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			session := connect(t, api.handler())

			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tt.tool, Arguments: tt.args})

			require.NoError(t, err)
			require.False(t, res.IsError, textOf(t, res))
			tt.want.authz = "Bearer fuse_key"
			assert.Equal(t, tt.want, api.lastCall(t))
		})
	}
}

func TestNewHandler_BackfillRefusesTooManyOpenRuns(t *testing.T) {
	api := &fakeAPI{}
	session := connect(t, api.handler())

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "backfill_schedule", Arguments: map[string]any{"schemaId": "daily", "from": "2026-12-01", "concurrency": 51},
	})

	if err == nil {
		assert.True(t, res.IsError)
	}
	assert.Empty(t, api.calls)
}
