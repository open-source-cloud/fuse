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

// Traces checks what is kept of a trace, and that its steps come from the journal. The workflow with
// this id exists.
func Traces(t *testing.T, journal repositories.JournalRepository, traces repositories.TraceRepository, id string) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	duration, reason := "1s", "no such booking"
	trace := &workflow.ExecutionTrace{
		WorkflowID: id, SchemaID: "schema-" + id, Status: workflow.StateFinished,
		TriggeredAt: now, CompletedAt: &now, Duration: &duration, Error: &reason,
	}
	require.NoError(t, journal.Append(id,
		workflow.JournalEntry{Sequence: 1, Timestamp: now, Type: workflow.JournalStepStarted, FunctionNodeID: "a", ExecID: "exec-a", Input: map[string]any{"a": "b"}},
		workflow.JournalEntry{Sequence: 2, Timestamp: now, Type: workflow.JournalStepCompleted, FunctionNodeID: "a", ExecID: "exec-a",
			Result: &pkgwf.FunctionResult{Output: pkgwf.NewFunctionSuccessOutput(map[string]any{"n": 1})}},
	))

	require.NoError(t, traces.Save(trace))
	require.NoError(t, traces.Save(trace), "a save replaces the one before")
	found, err := traces.FindByWorkflowID(id)
	require.NoError(t, err)
	status := workflow.StateFinished.String()
	list, err := traces.FindBySchemaID("schema-"+id, repositories.TraceQueryOpts{Status: &status})
	require.NoError(t, err)

	assert.Equal(t, workflow.StateFinished, found.Status)
	require.NotNil(t, found.CompletedAt)
	assert.WithinDuration(t, now, *found.CompletedAt, 0)
	assert.Equal(t, &reason, found.Error)
	assert.Equal(t, 1, list.Total)
	require.Len(t, found.Steps, 1)
	assert.Equal(t, map[string]any{"a": "b"}, found.Steps[0].Input)
	require.NotNil(t, found.Steps[0].Output)

	require.NoError(t, traces.Delete(id))
	_, err = traces.FindByWorkflowID(id)
	assert.ErrorIs(t, err, repositories.ErrTraceNotFound)
}
