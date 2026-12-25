package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestWorkflowTraceHandler_HandleGet_BeforeAndAfterTheEnd(t *testing.T) {
	graph, err := internalworkflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	journal := func(states ...internalworkflow.State) []internalworkflow.JournalEntry {
		entries := make([]internalworkflow.JournalEntry, 0, 1+len(states))
		entries = append(entries, internalworkflow.JournalEntry{Type: internalworkflow.JournalStepStarted, ExecID: "a", FunctionNodeID: "wait"})
		for _, state := range states {
			entries = append(entries, internalworkflow.JournalEntry{Type: internalworkflow.JournalStateChanged, State: state})
		}
		return entries
	}
	reason := "earlier failure"
	tests := []struct {
		name       string
		state      internalworkflow.State
		journal    []internalworkflow.JournalEntry
		saved      *internalworkflow.ExecutionTrace
		wantSteps  int
		wantReason *string
	}{
		{name: "sleeping", state: internalworkflow.StateSleeping, journal: journal(internalworkflow.StateRunning), wantSteps: 1},
		{
			name: "running again after a retry", state: internalworkflow.StateRunning,
			journal: journal(internalworkflow.StateError, internalworkflow.StateRunning),
			saved:   &internalworkflow.ExecutionTrace{Status: internalworkflow.StateError, Error: &reason}, wantSteps: 1,
		},
		{
			name: "ended", state: internalworkflow.StateError,
			saved: &internalworkflow.ExecutionTrace{Status: internalworkflow.StateError, Error: &reason}, wantReason: &reason,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			workflows, traces, journals := repositories.NewMemoryWorkflowRepository(), repositories.NewMemoryTraceRepository(), repositories.NewMemoryJournalRepository()
			id := workflow.NewID()
			wf := internalworkflow.New(id, graph, "default")
			wf.SetState(tt.state)
			require.NoError(t, workflows.Save(wf))
			require.NoError(t, journals.Append(id.String(), tt.journal...))
			if tt.saved != nil {
				tt.saved.WorkflowID = id.String()
				require.NoError(t, traces.Save(tt.saved))
			}
			h := NewWorkflowTraceHandlerFactory(traces, workflows, journals).Factory().(*WorkflowTraceHandler)
			w := httptest.NewRecorder()
			r := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/", nil), map[string]string{"workflowID": id.String()})

			// Act
			require.NoError(t, h.HandleGet(gen.PID{}, w, r))

			// Assert
			require.Equal(t, http.StatusOK, w.Code)
			var got internalworkflow.ExecutionTrace
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			assert.Equal(t, tt.state, got.Status)
			assert.Len(t, got.Steps, tt.wantSteps)
			assert.Equal(t, tt.wantReason, got.Error)
			assert.Nil(t, got.CompletedAt)
		})
	}
}
