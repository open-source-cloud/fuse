package mysql_test

import (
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
