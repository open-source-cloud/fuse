package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/messaging"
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

type sentMessages struct {
	awakeablesProcess
	messages []any
}

func (p *sentMessages) Send(_ any, message any) error {
	p.messages = append(p.messages, message)
	return nil
}

func undoTestWorkflow(t *testing.T, state internalworkflow.State) repositories.WorkflowRepository {
	t.Helper()
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: "s", Name: "s",
		Nodes: []*internalworkflow.NodeSchema{{ID: "a", Function: "debug/nil"}, {ID: "b", Function: "debug/nil"}},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "a", To: "b"}},
	})
	require.NoError(t, err)
	wf := internalworkflow.New(workflow.ID("wf-1"), graph, "default")
	wf.SetState(state)
	repo := repositories.NewMemoryWorkflowRepository()
	require.NoError(t, repo.Save(wf))
	return repo
}

func post(path, body string) (*httptest.ResponseRecorder, *http.Request) {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	return httptest.NewRecorder(), mux.SetURLVars(r, map[string]string{"workflowID": "wf-1"})
}

func TestCancelWorkflowHandler_SkipUndo(t *testing.T) {
	for body, want := range map[string]messaging.Message{
		`{"reason":"test"}`:                 messaging.NewCancelWorkflowMessage("wf-1", "test"),
		`{"reason":"test","skipUndo":true}`: messaging.NewCancelWithoutUndoMessage("wf-1", "test"),
	} {
		process := &sentMessages{}
		h := &CancelWorkflowHandler{workflowRepo: undoTestWorkflow(t, internalworkflow.StateRunning)}
		h.Process = process
		w, r := post("/v1/workflows/wf-1/cancel", body)

		require.NoError(t, h.HandlePost(gen.PID{}, w, r))

		assert.Equal(t, []any{want}, process.messages)
	}
}

func TestRetry_RefusedAfterAnUndo(t *testing.T) {
	journal := repositories.NewMemoryJournalRepository()
	require.NoError(t, journal.Append("wf-1",
		internalworkflow.JournalEntry{Sequence: 1, Type: internalworkflow.JournalUndoStarted, ExecID: "u-1"}))
	workflows := undoTestWorkflow(t, internalworkflow.StateError)
	process := &sentMessages{}
	node := &RetryNodeHandler{workflowRepo: workflows, journalRepo: journal}
	node.Process = process
	whole := &RetryWorkflowHandler{workflowRepo: workflows, journalRepo: journal}
	whole.Process = process

	for path, handle := range map[string]func(gen.PID, http.ResponseWriter, *http.Request) error{
		"retry-node": node.HandlePost, "retry": whole.HandlePost,
	} {
		w, r := post("/v1/workflows/wf-1/"+path, `{"execId":"e-1"}`)

		require.NoError(t, handle(gen.PID{}, w, r))

		assert.Equal(t, http.StatusConflict, w.Code, path)
		assert.Contains(t, w.Body.String(), WorkflowUndone, path)
	}
	assert.Empty(t, process.messages)
}
