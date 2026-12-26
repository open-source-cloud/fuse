//go:build functional

package functional_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestPostgresAwakeableRepository_WaitsWithAKey(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	workflows, graphs := postgres.NewWorkflowRepository(pool, store), postgres.NewGraphRepository(pool, store)
	repotest.Awakeables(t, postgres.NewAwakeableRepository(pool, store), func(t *testing.T, environment string) workflow.ID {
		wf := newTestWorkflowWithEnv(t, environment)
		require.NoError(t, graphs.Save(wf.Graph()))
		require.NoError(t, workflows.Save(wf))
		return wf.ID()
	}, func(t *testing.T, id workflow.ID) {
		_, err := pool.Exec(t.Context(), `UPDATE workflows SET state = 'error' WHERE workflow_id = $1`, id.String())
		require.NoError(t, err)
	})
}
