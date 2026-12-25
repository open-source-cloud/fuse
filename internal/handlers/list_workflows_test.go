package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func saveRun(t *testing.T, repo repositories.WorkflowRepository, id, schemaID string, state internalworkflow.State) {
	t.Helper()
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: schemaID, Name: schemaID,
		Nodes: []*internalworkflow.NodeSchema{{ID: "a", Function: "debug/nil"}, {ID: "b", Function: "debug/nil"}},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "a", To: "b"}},
	})
	require.NoError(t, err)
	wf := internalworkflow.New(workflow.ID(id), graph, "default")
	wf.SetState(state)
	require.NoError(t, repo.Save(wf))
}

func TestListWorkflowsHandler_HandleGet_Filters(t *testing.T) {
	repo := repositories.NewMemoryWorkflowRepository()
	saveRun(t, repo, "orders-ok", "orders", internalworkflow.StateFinished)
	saveRun(t, repo, "orders-bad", "orders", internalworkflow.StateError)
	saveRun(t, repo, "mail-bad", "mail", internalworkflow.StateError)

	tests := []struct {
		name     string
		query    string
		wantCode int
		wantIDs  []string
	}{
		{name: "every schema", wantCode: http.StatusOK, wantIDs: []string{"orders-ok", "orders-bad", "mail-bad"}},
		{name: "by status", query: "?status=error", wantCode: http.StatusOK, wantIDs: []string{"orders-bad", "mail-bad"}},
		{name: "by schema and status", query: "?schemaId=orders&status=error", wantCode: http.StatusOK, wantIDs: []string{"orders-bad"}},
		{name: "later than every run", query: "?from=2999-01-01T00:00:00Z", wantCode: http.StatusOK, wantIDs: []string{}},
		{name: "unknown status", query: "?status=failed", wantCode: http.StatusBadRequest},
		{name: "environment", query: "?environment=default", wantCode: http.StatusOK, wantIDs: []string{"orders-ok", "orders-bad", "mail-bad"}},
		{name: "metadata no run has", query: "?meta.client=acme", wantCode: http.StatusOK, wantIDs: []string{}},
		{name: "metadata twice", query: "?meta.client=a&meta.client=b", wantCode: http.StatusBadRequest},
		{name: "metadata without a name", query: "?meta.=a", wantCode: http.StatusBadRequest},
		{name: "date without time", query: "?from=2026-12-24", wantCode: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &ListWorkflowsHandler{workflowRepo: repo}
			h.Process = awakeablesProcess{}
			w := httptest.NewRecorder()

			require.NoError(t, h.HandleGet(gen.PID{}, w, httptest.NewRequest(http.MethodGet, "/v1/workflows"+tt.query, nil)))

			require.Equal(t, tt.wantCode, w.Code, w.Body.String())
			if tt.wantCode != http.StatusOK {
				return
			}
			var page repositories.ExecutionListResult
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
			ids := []string{}
			for _, item := range page.Items {
				ids = append(ids, item.WorkflowID)
				assert.False(t, item.CreatedAt.IsZero())
			}
			assert.ElementsMatch(t, tt.wantIDs, ids)
			assert.Equal(t, len(tt.wantIDs), page.Total)
		})
	}
}
