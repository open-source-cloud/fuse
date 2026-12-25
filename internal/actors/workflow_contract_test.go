package actors

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// flakyModels fails the given number of times before it answers.
type flakyModels struct {
	failures int
	calls    int
	schema   string
}

func (m *flakyModels) Find(id string, _ int) (*datamodel.Model, error) {
	m.calls++
	if m.calls <= m.failures {
		return nil, errors.New("connection refused")
	}
	if m.schema == "" {
		return nil, datamodel.ErrNotFound
	}
	return &datamodel.Model{ID: id, Version: 1, Schema: []byte(m.schema)}, nil
}

func TestWorkflowHandler_CheckWorkflowCompletion_TellsAStorageFailureFromAWrongResult(t *testing.T) {
	const fits, doesNotFit = `{"type":"object"}`, `{"type":"integer"}`
	delays := contractRetryDelays
	contractRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { contractRetryDelays = delays })
	tests := []struct {
		name      string
		models    *flakyModels
		wantState internalworkflow.State
		wantError string
		wantCalls int
	}{
		{name: "a short failure does not matter", models: &flakyModels{failures: 2, schema: fits}, wantState: internalworkflow.StateFinished, wantCalls: 3},
		{name: "a long failure is the reason", models: &flakyModels{failures: 9, schema: fits}, wantState: internalworkflow.StateError, wantError: "the result could not be checked: the data model could not be read: order: connection refused", wantCalls: 3},
		{name: "a deleted model is not tried again", models: &flakyModels{}, wantState: internalworkflow.StateError, wantError: "the result could not be checked: order: data model not found", wantCalls: 1},
		{name: "a wrong result is not tried again", models: &flakyModels{schema: doesNotFit}, wantState: internalworkflow.StateError, wantError: "the result does not fit the output of the workflow: ", wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			handler, saves := newTerminalHandler(t)
			graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
				ID: "typed", Name: "Typed",
				Output: &internalworkflow.OutputContract{DataContract: internalworkflow.DataContract{Model: "order"}},
				Nodes:  []*internalworkflow.NodeSchema{{ID: "a", Function: "fuse/pkg/debug/nil"}, {ID: "b", Function: "fuse/pkg/debug/nil"}},
				Edges:  []*internalworkflow.EdgeSchema{{ID: "e", From: "a", To: "b"}},
			})
			require.NoError(t, err)
			handler.workflow = internalworkflow.New("wf-1", graph, "default")
			handler.workflow.RestoreAggregatedOutput(map[string]any{"b": map[string]any{}})
			spy := &notifierSpy{repo: saves}
			handler.failureNotifier = spy
			handler.contracts = contract.NewChecker(datamodel.NewRegistry(tt.models))

			// Act
			handler.checkWorkflowCompletion()

			// Assert
			assert.Equal(t, tt.wantState, saves.state)
			assert.Equal(t, tt.wantCalls, tt.models.calls)
			if tt.wantError == "" {
				assert.Empty(t, spy.recorded)
				return
			}
			require.Len(t, spy.recorded, 1)
			assert.Contains(t, spy.recorded[0].reason, tt.wantError)
		})
	}
}
