package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sendCounter counts the messages a handler sends to other actors.
type sendCounter struct {
	awakeablesProcess
	sent int
}

func (p *sendCounter) Send(any, any) error {
	p.sent++
	return nil
}

func TestCancelWorkflowHandler_HandlePost_AnswersByState(t *testing.T) {
	tests := []struct {
		name     string
		state    internalworkflow.State // empty: the workflow does not exist
		wantCode int
		wantBody string
		wantSent int
	}{
		{name: "running", state: internalworkflow.StateRunning, wantCode: http.StatusOK, wantBody: `"status":"cancelled"`, wantSent: 1},
		{name: "sleeping", state: internalworkflow.StateSleeping, wantCode: http.StatusOK, wantBody: `"status":"cancelled"`, wantSent: 1},
		{name: "already cancelled", state: internalworkflow.StateCancelled, wantCode: http.StatusOK, wantBody: `"status":"cancelled"`, wantSent: 1},
		{name: "finished", state: internalworkflow.StateFinished, wantCode: http.StatusConflict, wantBody: WorkflowEnded},
		{name: "failed", state: internalworkflow.StateError, wantCode: http.StatusConflict, wantBody: WorkflowEnded},
		{name: "unknown", wantCode: http.StatusNotFound, wantBody: EntityNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := repositories.NewMemoryWorkflowRepository()
			if tt.state != "" {
				graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
					ID: "s", Name: "s",
					Nodes: []*internalworkflow.NodeSchema{{ID: "a", Function: "debug/nil"}, {ID: "b", Function: "debug/nil"}},
					Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "a", To: "b"}},
				})
				require.NoError(t, err)
				wf := internalworkflow.New(workflow.ID("wf-1"), graph, "default")
				wf.SetState(tt.state)
				require.NoError(t, repo.Save(wf))
			}
			process := &sendCounter{}
			h := &CancelWorkflowHandler{workflowRepo: repo}
			h.Process = process
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/v1/workflows/wf-1/cancel", strings.NewReader(`{"reason":"test"}`))

			require.NoError(t, h.HandlePost(gen.PID{}, w, mux.SetURLVars(r, map[string]string{"workflowID": "wf-1"})))

			assert.Equal(t, tt.wantCode, w.Code)
			assert.Contains(t, w.Body.String(), tt.wantBody)
			assert.Equal(t, tt.wantSent, process.sent)
		})
	}
}
