package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// slowJournal counts the full reads, in all and at the same time.
type slowJournal struct {
	repositories.JournalRepository
	reads, now, most atomic.Int32
}

func (j *slowJournal) LoadAll(id string) ([]internalworkflow.JournalEntry, error) {
	j.reads.Add(1)
	j.most.Store(max(j.most.Load(), j.now.Add(1)))
	defer j.now.Add(-1)
	time.Sleep(10 * time.Millisecond)
	return j.JournalRepository.LoadAll(id)
}

func snapshotOfOneStep(t *testing.T) (*GetWorkflowSnapshotHandlerFactory, *slowJournal, string) {
	t.Helper()
	graph, err := internalworkflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	workflows, journal := repositories.NewMemoryWorkflowRepository(), &slowJournal{JournalRepository: repositories.NewMemoryJournalRepository()}
	id := workflow.NewID()
	wf := internalworkflow.New(id, graph, "default")
	wf.SetState(internalworkflow.StateFinished)
	wf.RestoreAggregatedOutput(map[string]any{"wait": map[string]any{"rows": "many"}})
	require.NoError(t, workflows.Save(wf))
	result := workflow.NewFunctionResultSuccessWith(map[string]any{"rows": "many"})
	require.NoError(t, journal.Append(id.String(),
		internalworkflow.JournalEntry{Sequence: 1, Type: internalworkflow.JournalStepStarted, ExecID: "a", FunctionNodeID: "wait", Input: map[string]any{"file": "large"}},
		internalworkflow.JournalEntry{Sequence: 2, Type: internalworkflow.JournalStepCompleted, ExecID: "a", FunctionNodeID: "wait", Result: &result},
		internalworkflow.JournalEntry{Sequence: 3, Type: internalworkflow.JournalStateChanged, State: internalworkflow.StateFinished},
	))
	return NewGetWorkflowSnapshotHandlerFactory(workflows, journal), journal, id.String()
}

func askSnapshot(ctx context.Context, t *testing.T, factory *GetWorkflowSnapshotHandlerFactory, id, query string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := mux.SetURLVars(httptest.NewRequestWithContext(ctx, http.MethodGet, "/"+query, nil), map[string]string{"workflowID": id})
	assert.NoError(t, factory.Factory().(*GetWorkflowSnapshotHandler).HandleGet(gen.PID{}, w, r))
	return w
}

func TestGetWorkflowSnapshotHandler_HandleGet_Data(t *testing.T) {
	tests := []struct {
		name, query string
		withData    bool
	}{
		{name: "by default", query: "", withData: true},
		{name: "asked for", query: "?data=true", withData: true},
		{name: "left out", query: "?data=false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			factory, journal, id := snapshotOfOneStep(t)

			// Act
			w := askSnapshot(t.Context(), t, factory, id, tt.query)

			// Assert
			require.Equal(t, http.StatusOK, w.Code)
			var got internalworkflow.ExecutionSnapshot
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			assert.Equal(t, "finished", got.Status)
			assert.Equal(t, mocks.SmallTestGraphSchema().ID, got.SchemaID)
			require.Len(t, got.NodeRuns, 1)
			assert.Equal(t, "completed", got.NodeRuns[0].Status)
			assert.Len(t, got.Timeline, 3)
			assert.Equal(t, !tt.withData, got.DataOmitted)
			if tt.withData {
				assert.Equal(t, map[string]any{"file": "large"}, got.NodeRuns[0].Input)
				assert.Equal(t, map[string]any{"rows": "many"}, got.NodeRuns[0].Output)
				assert.NotEmpty(t, got.AggregatedOutputs)
				return
			}
			assert.Empty(t, got.NodeRuns[0].Input)
			assert.Empty(t, got.NodeRuns[0].Output)
			assert.Empty(t, got.AggregatedOutputs)
			assert.Zero(t, journal.reads.Load(), "the data was read from the store")
		})
	}
}

func TestGetWorkflowSnapshotHandler_HandleGet_OneWithDataAtATime(t *testing.T) {
	// Arrange
	factory, journal, id := snapshotOfOneStep(t)

	// Act
	var requests sync.WaitGroup
	for range 5 {
		requests.Go(func() {
			assert.Equal(t, http.StatusOK, askSnapshot(t.Context(), t, factory, id, "").Code)
		})
	}
	requests.Wait()

	// Assert
	assert.EqualValues(t, 5, journal.reads.Load())
	assert.EqualValues(t, 1, journal.most.Load())
}

func TestGetWorkflowSnapshotHandler_HandleGet_NobodyWaitsForTheAnswer(t *testing.T) {
	// Arrange
	factory, journal, id := snapshotOfOneStep(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// Act
	askSnapshot(ctx, t, factory, id, "")

	// Assert
	assert.Zero(t, journal.reads.Load())
}
