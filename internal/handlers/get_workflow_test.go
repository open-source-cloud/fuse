package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/failure"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runend"
	"github.com/open-source-cloud/fuse/internal/spend"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestGetWorkflowHandler_HandleGet_FailureNotices(t *testing.T) {
	graph, err := internalworkflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	sentAt := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		state internalworkflow.State
		store bool
		want  string
	}{
		{name: "failed with notices", state: internalworkflow.StateError, store: true, want: `,"failureNotices":[{"channel":"email","status":"sent","attempts":2,"sentAt":"2026-12-24T10:00:00Z"}]`},
		{name: "failed with nobody to tell", state: internalworkflow.StateError},
		{name: "running again after a retry", state: internalworkflow.StateRunning, store: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			workflows, failures := repositories.NewMemoryWorkflowRepository(), repositories.NewMemoryFailureRepository()
			wf := internalworkflow.New(workflow.NewID(), graph, "default")
			wf.SetState(tt.state)
			require.NoError(t, workflows.Save(wf))
			if tt.store {
				_, err := failures.Create(&failure.Failure{WorkflowID: wf.ID(), Notices: []failure.Notice{
					{Channel: "email", Status: failure.StatusSent, Attempts: 2, SentAt: &sentAt},
				}})
				require.NoError(t, err)
			}
			h := NewGetWorkflowHandlerFactory(workflows, repositories.NewMemoryReplayRepository(workflows, nil), failures, repositories.NewMemoryDebounceRepository(), repositories.NewMemoryRunEndRepository(), repositories.NewMemorySpendRepository()).Factory().(*GetWorkflowHandler)
			w := httptest.NewRecorder()
			r := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/", nil), map[string]string{"workflowID": wf.ID().String()})

			// Act
			require.NoError(t, h.HandleGet(gen.PID{}, w, r))

			// Assert
			assert.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, `{"workflowId":"`+wf.ID().String()+`","status":"`+tt.state.String()+`"`+tt.want+`}`, w.Body.String())
		})
	}
}

func TestGetWorkflowHandler_HandleGet_JoinedInto(t *testing.T) {
	graph, err := internalworkflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	workflows, debounces := repositories.NewMemoryWorkflowRepository(), repositories.NewMemoryDebounceRepository()
	wf := internalworkflow.New(workflow.NewID(), graph, "default")
	wf.SetState(internalworkflow.StateCancelled)
	require.NoError(t, workflows.Save(wf))
	for _, id := range []string{wf.ID().String(), "latest"} {
		_, _, err := debounces.Join("node", repositories.DebounceRequest{WorkflowID: id, SchemaID: "s", Wait: time.Hour, MaxWait: time.Hour})
		require.NoError(t, err)
	}
	h := &GetWorkflowHandler{workflowRepo: workflows, replayRepo: repositories.NewMemoryReplayRepository(workflows, nil), debounces: debounces, ends: repositories.NewMemoryRunEndRepository(), spent: repositories.NewMemorySpendRepository()}
	w := httptest.NewRecorder()
	r := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/", nil), map[string]string{"workflowID": wf.ID().String()})

	require.NoError(t, h.HandleGet(gen.PID{}, w, r))

	assert.JSONEq(t, `{"workflowId":"`+wf.ID().String()+`","status":"cancelled","joinedInto":"latest"}`, w.Body.String())
}

func TestGetWorkflowHandler_HandleGet_EndNoticesAndSpend(t *testing.T) {
	workflows, ends := repositories.NewMemoryWorkflowRepository(), repositories.NewMemoryRunEndRepository()
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: "orders", Name: "Orders",
		Nodes: []*internalworkflow.NodeSchema{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "end", Function: "fuse/pkg/debug/nil"}},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "start", To: "end"}},
	})
	require.NoError(t, err)
	wf := internalworkflow.New("run-1", graph, "default")
	wf.SetState(internalworkflow.StateFinished)
	require.NoError(t, workflows.Save(wf))
	_, err = ends.Create(&runend.End{WorkflowID: "run-1", Sequence: 6, State: "finished", Notices: []runend.Notice{
		{Source: runend.SourceEngine, Status: runend.StatusPending, Attempts: 1, Error: "the webhook answered HTTP 502"},
	}})
	require.NoError(t, err)
	spent := repositories.NewMemorySpendRepository()
	require.NoError(t, spent.Add(spend.Charge{WorkflowID: "run-1", SchemaID: "orders", At: time.Now(), Cost: spend.FromFloat(0.25)}))
	h := &GetWorkflowHandler{workflowRepo: workflows, replayRepo: repositories.NewMemoryReplayRepository(workflows, nil), ends: ends, spent: spent}
	w := httptest.NewRecorder()

	require.NoError(t, h.HandleGet(gen.PID{}, w, mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/", nil), map[string]string{"workflowID": "run-1"})))

	assert.JSONEq(t, `{"workflowId":"run-1","status":"finished","endNotices":[
		{"id":"run-1-6","result":"finished","source":"engine","status":"pending","attempts":1,"error":"the webhook answered HTTP 502"}],
		"aiSpend":{"costUsd":0.25,"unpricedCalls":0}}`, w.Body.String())
}
