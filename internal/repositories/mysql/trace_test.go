package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestTraceRepository_SaveAndQuery(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewTraceRepository(db, store)
	saveWorkflow(t, db, store, "wf-t")
	now := time.Now().UTC().Truncate(time.Microsecond)
	duration := "1s"
	trace := &workflow.ExecutionTrace{
		WorkflowID: "wf-t", SchemaID: "schema-t", Status: workflow.StateFinished,
		TriggeredAt: now, CompletedAt: &now, Duration: &duration,
		Steps: []workflow.ExecutionStepTrace{{
			ExecID: "exec-1", ThreadID: 1, FunctionNodeID: "node-a", StartedAt: now,
			Input: map[string]any{"a": "b"}, Status: "completed", Attempt: 1,
		}},
	}

	require.NoError(t, repo.Save(trace))
	require.NoError(t, repo.Save(trace))
	found, err := repo.FindByWorkflowID("wf-t")
	require.NoError(t, err)
	status := "finished"
	result, err := repo.FindBySchemaID("schema-t", repositories.TraceQueryOpts{Status: &status})
	require.NoError(t, err)

	assert.Equal(t, workflow.StateFinished, found.Status)
	assert.Equal(t, now, *found.CompletedAt)
	require.Len(t, found.Steps, 1)
	assert.Equal(t, map[string]any{"a": "b"}, found.Steps[0].Input)
	assert.Equal(t, 1, result.Total)

	require.NoError(t, repo.Delete("wf-t"))
	_, err = repo.FindByWorkflowID("wf-t")
	assert.ErrorIs(t, err, repositories.ErrTraceNotFound)
}

func TestTraceRepository_StepWithoutItsPayload(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewTraceRepository(db, store)
	saveWorkflow(t, db, store, "wf-lost")
	require.NoError(t, repo.Save(&workflow.ExecutionTrace{
		WorkflowID: "wf-lost", SchemaID: "schema-t", Status: workflow.StateFinished, TriggeredAt: time.Now().UTC(),
		Steps: []workflow.ExecutionStepTrace{{
			ExecID: "exec-1", FunctionNodeID: "node-a", StartedAt: time.Now().UTC(),
			Input: map[string]any{"a": "b"}, Output: &pkgwf.FunctionOutput{Status: pkgwf.FunctionSuccess}, Status: "completed", Attempt: 1,
		}},
	}))
	afterRestart := mysql.NewTraceRepository(db, objectstore.NewMemoryObjectStore())

	found, err := afterRestart.FindByWorkflowID("wf-lost")

	require.NoError(t, err)
	require.Len(t, found.Steps, 1)
	assert.Equal(t, "completed", found.Steps[0].Status)
	assert.Nil(t, found.Steps[0].Input)
	assert.Nil(t, found.Steps[0].Output)
}

func TestTraceRepository_KeepsHowStepsWereUndone(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	saveWorkflow(t, db, store, "wf-undo")

	repotest.TraceUndos(t, mysql.NewTraceRepository(db, store), "wf-undo")
}
