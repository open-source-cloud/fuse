package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

func TestAISpendHandler_HandleGet(t *testing.T) {
	// Arrange
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: "summary", Name: "Summary", RunMetadata: map[string]string{"client": "{{input.client}}"},
		Nodes: []*internalworkflow.NodeSchema{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "end", Function: "fuse/pkg/debug/nil"}},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "start", To: "end"}},
	})
	require.NoError(t, err)
	workflows := repositories.NewMemoryWorkflowRepository()
	run := internalworkflow.New("run-1", graph, "default")
	run.Accept(map[string]any{"client": "acme"})
	require.NoError(t, workflows.Create(run))
	store := repositories.NewMemorySpendRepository().WithMetadataOf(workflows)
	for _, c := range []spend.Charge{
		{WorkflowID: "run-1", SchemaID: "summary", At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Cost: spend.FromFloat(0.25)},
		{WorkflowID: "run-1", SchemaID: "summary", At: time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC), Unpriced: true},
		{SchemaID: "other", At: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC), Cost: spend.FromFloat(1)},
		{SchemaID: "other", At: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Cost: spend.FromFloat(50)},
	} {
		require.NoError(t, store.Add(c))
	}
	const december = "?from=2026-12-01&to=2026-12-31"
	tests := []struct {
		name, query string
		want        string
	}{
		{name: "by schema", query: december, want: `{"from":"2026-12-01","to":"2026-12-31","groupBy":"schema","more":false,
			"total":{"costUsd":1.25,"unpricedCalls":1},
			"items":[{"key":"other","costUsd":1,"unpricedCalls":0},{"key":"summary","costUsd":0.25,"unpricedCalls":1}]}`},
		{name: "by client", query: december + "&groupBy=meta.client", want: `{"from":"2026-12-01","to":"2026-12-31","groupBy":"meta.client","more":false,
			"total":{"costUsd":1.25,"unpricedCalls":1}, "items":[{"key":"acme","costUsd":0.25,"unpricedCalls":1}]}`},
		{name: "days of a client", query: december + "&groupBy=day&meta.client=acme&limit=1", want: `{"from":"2026-12-01","to":"2026-12-31","groupBy":"day","more":true,
			"total":{"costUsd":0.25,"unpricedCalls":1}, "items":[{"key":"2026-12-01","costUsd":0.25,"unpricedCalls":0}]}`},
		{name: "nothing", query: december + "&schemaId=none", want: `{"from":"2026-12-01","to":"2026-12-31","groupBy":"schema","more":false,
			"total":{"costUsd":0,"unpricedCalls":0}, "items":[]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, w := &AISpendHandler{spent: store}, httptest.NewRecorder()

			// Act
			require.NoError(t, h.HandleGet(gen.PID{}, w, httptest.NewRequest(http.MethodGet, "/v1/ai/spend"+tt.query, nil)))

			// Assert
			assert.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, tt.want, w.Body.String())
		})
	}
}

func TestSpendQuery_Refuses(t *testing.T) {
	tests := []struct{ name, query string }{
		{name: "a time instead of a day", query: "from=2026-12-01T00:00:00Z"},
		{name: "backwards", query: "from=2026-12-31&to=2026-12-01"},
		{name: "too long", query: "from=2025-01-01&to=2026-12-31"},
		{name: "unknown group", query: "groupBy=client"},
		{name: "invalid name", query: "groupBy=meta.1"},
		{name: "invalid limit", query: "limit=1001"},
		{name: "two values", query: "meta.client=a&meta.product=b"},
		{name: "a value and a group by value", query: "groupBy=meta.product&meta.client=a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, err := url.ParseQuery(tt.query)
			require.NoError(t, err)

			_, err = spendQuery(params, time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))

			assert.Error(t, err)
		})
	}
}

func TestSpendQuery_DefaultsToThisMonth(t *testing.T) {
	q, err := spendQuery(nil, time.Date(2026, 12, 25, 23, 0, 0, 0, time.FixedZone("-03", -3*60*60)))

	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), q.From)
	assert.Equal(t, time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC), q.Until, "it is the 26th in UTC, and that day is included")
	assert.Equal(t, spend.BySchema, q.GroupBy)
}
