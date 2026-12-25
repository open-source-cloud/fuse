package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func postRetryFromScratch(t *testing.T, arrange func(*internalworkflow.Workflow)) (*recordingProcess, *httptest.ResponseRecorder) {
	t.Helper()
	graphService := newTestGraphService(t)
	schema := mocks.SmallTestGraphSchema()
	graph, err := graphService.Upsert(schema.ID, schema)
	require.NoError(t, err)
	workflowRepo := repositories.NewMemoryWorkflowRepository()
	journalRepo := repositories.NewMemoryJournalRepository()
	wf := internalworkflow.New("wf-1", graph, "staging")
	wf.Accept(map[string]any{"orderId": 42})
	arrange(wf)
	require.NoError(t, workflowRepo.Create(wf))
	require.NoError(t, journalRepo.Append("wf-1", wf.Journal().Entries()...))

	process := &recordingProcess{}
	h := &RetryWorkflowHandler{workflowRepo: workflowRepo, journalRepo: journalRepo, acceptor: newTestAcceptor(graphService, workflowRepo)}
	h.Process = process
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/workflows/wf-1/retry", strings.NewReader(`{"strategy":"from-scratch"}`))
	require.NoError(t, h.HandlePost(gen.PID{}, w, mux.SetURLVars(r, map[string]string{"workflowID": "wf-1"})))
	return process, w
}

func TestRetryWorkflowHandler_HandlePost_FromScratchKeepsInputAndEnvironment(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(*internalworkflow.Workflow)
	}{
		{name: "started", arrange: func(wf *internalworkflow.Workflow) { wf.Trigger() }},
		{name: "started at a later step", arrange: func(wf *internalworkflow.Workflow) {
			wf.Journal().Append(internalworkflow.JournalEntry{
				Type: internalworkflow.JournalStepStarted, FunctionNodeID: "later", Input: map[string]any{"total": 5},
			})
		}},
		{name: "its input was refused", arrange: func(wf *internalworkflow.Workflow) { wf.Fail("the input does not fit") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			process, w := postRetryFromScratch(t, tt.arrange)

			require.Equal(t, http.StatusAccepted, w.Code)
			require.Len(t, process.sent, 1)
			msg, ok := process.sent[0].(messaging.Message)
			require.True(t, ok)
			trigger, err := msg.TriggerWorkflowMessage()
			require.NoError(t, err)
			assert.Equal(t, map[string]any{"orderId": 42}, trigger.Input)
			assert.Equal(t, "staging", trigger.Environment)
			assert.NotEqual(t, "wf-1", trigger.WorkflowID.String())
		})
	}
}

func TestRetryWorkflowHandler_HandlePost_FromScratchRefusesAWorkflowThatDidNotStart(t *testing.T) {
	process, w := postRetryFromScratch(t, func(*internalworkflow.Workflow) {})

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Empty(t, process.sent)
}
