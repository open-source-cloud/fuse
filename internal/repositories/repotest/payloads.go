package repotest

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// PayloadStores are the repositories that read payloads, over one database. Exec runs a statement,
// to write a row the way a newer version does.
type PayloadStores struct {
	Workflows repositories.WorkflowRepository
	Journal   repositories.JournalRepository
	Traces    repositories.TraceRepository
	Exec      func(t *testing.T, statement string)
}

// PayloadsInRows checks that payloads kept in the database are read like those of the object store
// (ADR-0102). The workflow with this id exists.
func PayloadsInRows(t *testing.T, stores PayloadStores, id string) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, stores.Journal.Append(id,
		workflow.JournalEntry{Sequence: 1, Timestamp: now, Type: workflow.JournalStateChanged, State: workflow.StateRunning},
		workflow.JournalEntry{Sequence: 2, Timestamp: now, Type: workflow.JournalStepStarted, FunctionNodeID: "a", ExecID: "exec-a"},
		workflow.JournalEntry{Sequence: 3, Timestamp: now.Add(time.Second), Type: workflow.JournalStepCompleted, FunctionNodeID: "a", ExecID: "exec-a"},
		workflow.JournalEntry{Sequence: 4, Timestamp: now.Add(time.Second), Type: workflow.JournalStepStarted, FunctionNodeID: "b", ExecID: "exec-b",
			Input: map[string]any{"large": "in the object store"}},
	))
	stores.Exec(t, fmt.Sprintf(`UPDATE journal_entries SET data_payload = '{"k":"v"}' WHERE workflow_id = '%s' AND sequence = 1`, id))
	stores.Exec(t, fmt.Sprintf(`UPDATE journal_entries SET input_payload = '{"name":"Zoë"}' WHERE workflow_id = '%s' AND sequence = 2`, id))
	stores.Exec(t, fmt.Sprintf(`UPDATE journal_entries SET result_payload = '{"output":{"status":"success","data":{"n":1}}}' WHERE workflow_id = '%s' AND sequence = 3`, id))
	stores.Exec(t, fmt.Sprintf(`UPDATE workflows SET output_ref = NULL, output_payload = '{"a":{"n":1}}' WHERE workflow_id = '%s'`, id))

	t.Run("the journal", func(t *testing.T) {
		entries, err := stores.Journal.LoadAll(id)

		require.NoError(t, err)
		require.Len(t, entries, 4)
		assert.Equal(t, map[string]any{"k": "v"}, entries[0].Data)
		assert.Equal(t, map[string]any{"name": "Zoë"}, entries[1].Input)
		require.NotNil(t, entries[2].Result)
		assert.Equal(t, pkgwf.FunctionSuccess, entries[2].Result.Output.Status)
		assert.Equal(t, map[string]any{"large": "in the object store"}, entries[3].Input)
		assert.Nil(t, entries[3].Result)
	})

	t.Run("the output of a workflow", func(t *testing.T) {
		wf, err := stores.Workflows.Get(id)

		require.NoError(t, err)
		assert.Equal(t, map[string]any{"a": map[string]any{"n": float64(1)}}, wf.AggregatedOutputSnapshot())
	})

	t.Run("a trace without steps takes them from the journal", func(t *testing.T) {
		require.NoError(t, stores.Traces.Save(&workflow.ExecutionTrace{
			WorkflowID: id, SchemaID: "schema-payloads", Status: workflow.StateFinished, TriggeredAt: now, CompletedAt: &now,
		}))

		one, err := stores.Traces.FindByWorkflowID(id)
		require.NoError(t, err)
		list, err := stores.Traces.FindBySchemaID("schema-payloads", repositories.TraceQueryOpts{})
		require.NoError(t, err)

		require.Len(t, one.Steps, 2)
		assert.Equal(t, "completed", one.Steps[0].Status)
		assert.Equal(t, map[string]any{"name": "Zoë"}, one.Steps[0].Input)
		require.NotNil(t, one.Steps[0].Output)
		assert.Equal(t, map[string]any{"n": float64(1)}, one.Steps[0].Output.Data)
		require.NotNil(t, one.Steps[0].Duration)
		assert.Equal(t, "1s", *one.Steps[0].Duration)
		require.Len(t, list.Traces, 1)
		assert.Equal(t, one.Steps, list.Traces[0].Steps)
	})
}
