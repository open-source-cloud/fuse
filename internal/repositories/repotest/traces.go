package repotest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// TraceUndos checks that a trace keeps how its steps were undone. The workflow must exist.
func TraceUndos(t *testing.T, repo repositories.TraceRepository, workflowID string) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	duration, reason := "1s", "no such booking"
	step := func(execID string, undo *workflow.StepUndoTrace) workflow.ExecutionStepTrace {
		return workflow.ExecutionStepTrace{ExecID: execID, FunctionNodeID: "node-" + execID, StartedAt: now, Status: "completed", Attempt: 1, Undo: undo}
	}
	trace := &workflow.ExecutionTrace{
		WorkflowID: workflowID, SchemaID: "schema-u", Status: workflow.StateError, TriggeredAt: now,
		Steps: []workflow.ExecutionStepTrace{
			step("done", &workflow.StepUndoTrace{
				ExecID: "undo-1", Function: "x/cancel", Status: workflow.UndoDone, StartedAt: now, CompletedAt: &now, Duration: &duration,
				Attempt: 2, Input: map[string]any{"id": "b-1"}, Output: &pkgwf.FunctionOutput{Status: pkgwf.FunctionSuccess, Data: map[string]any{"ok": true}},
			}),
			step("refused", &workflow.StepUndoTrace{ExecID: "undo-2", Function: "x/cancel", Status: workflow.UndoFailed, StartedAt: now, Attempt: 1, Error: &reason}),
			step("skipped", &workflow.StepUndoTrace{Function: "x/cancel", Status: workflow.UndoUnknown, StartedAt: now}),
			step("none", nil),
		},
	}

	require.NoError(t, repo.Save(trace))
	require.NoError(t, repo.Save(trace), "a save replaces the one before")
	found, err := repo.FindByWorkflowID(workflowID)
	require.NoError(t, err)

	require.Len(t, found.Steps, 4)
	for i := range trace.Steps {
		want, got := trace.Steps[i].Undo, found.Steps[i].Undo
		if want == nil {
			assert.Nil(t, got)
			continue
		}
		require.NotNil(t, got, trace.Steps[i].ExecID)
		assert.WithinDuration(t, want.StartedAt, got.StartedAt, 0)
		got.StartedAt = want.StartedAt
		if want.CompletedAt != nil {
			require.NotNil(t, got.CompletedAt)
			assert.WithinDuration(t, *want.CompletedAt, *got.CompletedAt, 0)
			got.CompletedAt = want.CompletedAt
		}
		assert.Equal(t, want, got)
	}
	require.NoError(t, repo.Delete(workflowID))
}
