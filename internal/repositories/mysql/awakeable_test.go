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

func TestAwakeableRepository_SaveFindAndResolve(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewAwakeableRepository(db, store)
	saveWorkflow(t, db, store, "wf-a")
	created := time.Now().UTC().Truncate(time.Microsecond)
	aw := &workflow.Awakeable{
		ID: "aw-1", WorkflowID: "wf-a", ExecID: "exec-1", ThreadID: 2, CreatedAt: created,
		Timeout: time.Minute, DeadlineAt: created.Add(time.Minute), Status: workflow.AwakeablePending,
	}

	require.NoError(t, repo.Save(aw))
	pending, err := repo.FindPending("wf-a")
	require.NoError(t, err)
	require.NoError(t, repo.Resolve("aw-1", map[string]any{"ok": true}, ""))
	resolved, err := repo.FindByID("aw-1")
	require.NoError(t, err)

	require.Len(t, pending, 1)
	assert.Equal(t, aw.DeadlineAt, pending[0].DeadlineAt)
	assert.Equal(t, time.Minute, pending[0].Timeout)
	assert.Equal(t, workflow.AwakeableResolved, resolved.Status)
	assert.Equal(t, map[string]any{"ok": true}, resolved.Result)
	assert.ErrorIs(t, repo.Resolve("aw-1", nil, ""), repositories.ErrAwakeableNotFound)
}

func TestAwakeableRepository_Close(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewAwakeableRepository(db, store)
	saveWorkflow(t, db, store, "wf-a")
	require.NoError(t, repo.Save(&workflow.Awakeable{
		ID: "aw-1", WorkflowID: "wf-a", ExecID: "exec-1", CreatedAt: time.Now().UTC(), Status: workflow.AwakeablePending,
	}))

	require.NoError(t, repo.Close("aw-1", workflow.AwakeableTimedOut))
	closed, err := repo.FindByID("aw-1")

	require.NoError(t, err)
	assert.Equal(t, workflow.AwakeableTimedOut, closed.Status)
	assert.ErrorIs(t, repo.Close("aw-1", workflow.AwakeableCancelled), repositories.ErrAwakeableNotFound)
	assert.ErrorIs(t, repo.Resolve("aw-1", nil, ""), repositories.ErrAwakeableNotFound)
}

func TestAwakeableRepository_WaitsWithAKey(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(t.Context(), query, args...)
		require.NoError(t, err)
	}
	repotest.Awakeables(t, mysql.NewAwakeableRepository(db, store), func(t *testing.T, environment string) pkgwf.ID {
		id := pkgwf.NewID()
		saveWorkflow(t, db, store, id.String())
		exec(t, `UPDATE workflows SET environment = ? WHERE workflow_id = ?`, environment, id.String())
		return id
	}, func(t *testing.T, id pkgwf.ID) {
		exec(t, `UPDATE workflows SET state = 'error' WHERE workflow_id = ?`, id.String())
	})
}
