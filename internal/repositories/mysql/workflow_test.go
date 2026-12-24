package mysql_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestWorkflowRepository_SaveGetAndQuery(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewWorkflowRepository(db, store)
	wf := saveWorkflow(t, db, store, "wf-1")

	got, err := repo.Get("wf-1")
	require.NoError(t, err)
	ids, err := repo.FindByState(workflow.StateRunning, workflow.StateSleeping)
	require.NoError(t, err)
	page, err := repo.FindExecutions(repositories.ExecutionListFilter{SchemaID: wf.Schema().ID, Status: "running"})
	require.NoError(t, err)

	everySchema, err := repo.FindExecutions(repositories.ExecutionListFilter{})
	require.NoError(t, err)
	assert.Equal(t, 1, everySchema.Total)
	assert.Len(t, everySchema.Items, 1)

	assert.True(t, repo.Exists("wf-1"))
	assert.False(t, repo.Exists("wf-missing"))
	assert.Equal(t, workflow.StateRunning, got.State())
	assert.Equal(t, "staging", got.Environment())
	assert.Equal(t, []string{"wf-1"}, ids)
	assert.Equal(t, 1, page.Total)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "running", page.Items[0].State)

	require.NoError(t, repo.SetSnapshotRef("wf-1", "snapshots/wf-1.json"))
	ref, err := repo.GetSnapshotRef("wf-1")
	require.NoError(t, err)
	assert.Equal(t, "snapshots/wf-1.json", ref)
}

func TestWorkflowRepository_SubWorkflowRefs(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewWorkflowRepository(db, store)
	saveWorkflow(t, db, store, "parent")
	ref := &workflow.SubWorkflowRef{
		ParentWorkflowID: "parent", ParentThreadID: 40000, ParentExecID: "exec-1",
		ChildWorkflowID: "child", ChildSchemaID: "child-schema", Async: true,
	}

	require.NoError(t, repo.SaveSubWorkflowRef(ref))
	require.NoError(t, repo.SaveSubWorkflowRef(ref)) // second save is a no-op
	found, err := repo.FindSubWorkflowRef("child")
	require.NoError(t, err)
	active, err := repo.FindActiveSubWorkflows("parent")
	require.NoError(t, err)

	assert.Equal(t, ref, found)
	assert.Len(t, active, 1)
}

func TestWorkflowRepository_GetMissingWorkflow(t *testing.T) {
	db := openTestDB(t)
	repo := mysql.NewWorkflowRepository(db, objectstore.NewMemoryObjectStore())

	_, err := repo.Get("wf-missing")

	require.ErrorIs(t, err, repositories.ErrWorkflowNotFound)
}

func TestWorkflowRepository_GetRestoresOutput(t *testing.T) {
	tests := []struct {
		name        string
		output      map[string]any
		dropObjects bool
		want        map[string]any
	}{
		{
			name:   "loads the stored output",
			output: map[string]any{"n1": map[string]any{"answer": 42}},
			want:   map[string]any{"n1": map[string]any{"answer": float64(42)}},
		},
		{name: "no output stays empty", want: map[string]any{}},
		{
			name:        "missing object leaves output empty",
			output:      map[string]any{"n1": "done"},
			dropObjects: true,
			want:        map[string]any{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := openTestDB(t)
			store := objectstore.NewMemoryObjectStore()
			wf := saveWorkflow(t, db, store, "wf-out")
			repo := mysql.NewWorkflowRepository(db, store)
			if tt.output != nil {
				wf.RestoreAggregatedOutput(tt.output)
				require.NoError(t, repo.Save(wf))
			}
			if tt.dropObjects {
				require.NoError(t, store.Delete(context.Background(), "workflows/wf-out/output.json"))
			}

			// Act
			got, err := repo.Get("wf-out")

			// Assert
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.AggregatedOutputSnapshot())
		})
	}
}

func TestWorkflowRepository_CreateRefusesExistingID(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewWorkflowRepository(db, store)
	first := saveWorkflow(t, db, store, "wf-create")

	err := repo.Create(workflow.New(first.ID(), first.Graph(), "other"))

	require.ErrorIs(t, err, repositories.ErrWorkflowExists)
	got, getErr := repo.Get("wf-create")
	require.NoError(t, getErr)
	assert.Equal(t, workflow.StateRunning, got.State())
	assert.Equal(t, "staging", got.Environment())
}
