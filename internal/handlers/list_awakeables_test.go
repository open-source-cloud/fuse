package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type awakeablesLog struct{ gen.Log }

func (awakeablesLog) Error(string, ...any)   {}
func (awakeablesLog) Info(string, ...any)    {}
func (awakeablesLog) Warning(string, ...any) {}
func (awakeablesLog) Debug(string, ...any)   {}

type awakeablesProcess struct{ gen.Process }

func (awakeablesProcess) Log() gen.Log { return awakeablesLog{} }

func newListAwakeablesHandler(t *testing.T, state internalworkflow.State) (*ListAwakeablesHandler, workflow.ID) {
	t.Helper()
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID:   "waits",
		Name: "waits",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "start", Function: "debug/nil"}, {ID: "approval", Function: "system/wait"},
		},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "start", To: "approval"}},
	})
	require.NoError(t, err)
	wf := internalworkflow.New(workflow.NewID(), graph, "default")
	wf.SetState(state)
	handler := &ListAwakeablesHandler{
		workflowRepo:  repositories.NewMemoryWorkflowRepository(),
		awakeableRepo: repositories.NewMemoryAwakeableRepository(),
		journalRepo:   repositories.NewMemoryJournalRepository(),
	}
	handler.Process = awakeablesProcess{}
	require.NoError(t, handler.workflowRepo.Save(wf))
	return handler, wf.ID()
}

func listAwakeables(t *testing.T, h *ListAwakeablesHandler, workflowID string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/v1/workflows/"+workflowID+"/awakeables", nil)
	require.NoError(t, h.HandleGet(gen.PID{}, w, mux.SetURLVars(r, map[string]string{"workflowID": workflowID})))
	return w.Code, w.Body.String()
}

func TestListAwakeablesHandler_HandleGet_PendingOldestFirst(t *testing.T) {
	// Arrange
	h, wfID := newListAwakeablesHandler(t, internalworkflow.StateSleeping)
	created := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	require.NoError(t, h.journalRepo.Append(wfID.String(), internalworkflow.JournalEntry{
		Sequence: 1, Type: internalworkflow.JournalStepStarted, ExecID: "exec-1", FunctionNodeID: "approval",
	}))
	for _, a := range []*internalworkflow.Awakeable{
		{ID: "second", CreatedAt: created.Add(time.Minute), ExecID: "exec-2"},
		{ID: "first", CreatedAt: created, ExecID: "exec-1", Timeout: time.Hour, DeadlineAt: created.Add(time.Hour)},
		{ID: "done", CreatedAt: created, ExecID: "exec-3", Status: internalworkflow.AwakeableResolved},
	} {
		a.WorkflowID = wfID
		if a.Status == "" {
			a.Status = internalworkflow.AwakeablePending
		}
		require.NoError(t, h.awakeableRepo.Save(a))
	}

	// Act
	code, body := listAwakeables(t, h, wfID.String())

	// Assert
	require.Equal(t, http.StatusOK, code)
	var resp dtos.AwakeableListResponse
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	deadline := created.Add(time.Hour)
	assert.Equal(t, []dtos.AwakeableDTO{
		{AwakeableID: "first", WorkflowID: wfID.String(), NodeID: "approval", ExecID: "exec-1", CreatedAt: created, DeadlineAt: &deadline},
		{AwakeableID: "second", WorkflowID: wfID.String(), ExecID: "exec-2", CreatedAt: created.Add(time.Minute)},
	}, resp.Items)
}

func TestListAwakeablesHandler_HandleGet_EndedWorkflowWaitsOnNothing(t *testing.T) {
	h, wfID := newListAwakeablesHandler(t, internalworkflow.StateError)
	require.NoError(t, h.awakeableRepo.Save(&internalworkflow.Awakeable{
		ID: "left-behind", WorkflowID: wfID, Status: internalworkflow.AwakeablePending,
	}))

	code, body := listAwakeables(t, h, wfID.String())

	assert.Equal(t, http.StatusOK, code)
	assert.JSONEq(t, `{"items":[]}`, body)
}

func TestListAwakeablesHandler_HandleGet_UnknownWorkflow(t *testing.T) {
	h, _ := newListAwakeablesHandler(t, internalworkflow.StateSleeping)

	code, _ := listAwakeables(t, h, "missing")

	assert.Equal(t, http.StatusNotFound, code)
}
