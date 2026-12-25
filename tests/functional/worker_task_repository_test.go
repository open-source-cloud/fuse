//go:build functional

package functional_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

func TestPostgresWorkerTaskRepository(t *testing.T) {
	repotest.WorkerTasks(t, func(t *testing.T) repotest.WorkerTaskStores {
		pool := setupTestPool(t)
		store := testObjectStore()
		graph, err := internalworkflow.NewGraph(mocks.SmallTestGraphSchema())
		require.NoError(t, err)
		require.NoError(t, postgres.NewGraphRepository(pool, store).Save(graph))
		return repotest.WorkerTaskStores{
			Tasks:   postgres.NewWorkerTaskRepository(pool),
			Signals: postgres.NewSignalRepository(pool),
			SaveWorkflow: func(t *testing.T, id string) {
				wf := internalworkflow.New(workflow.ID(id), graph, "default")
				require.NoError(t, postgres.NewWorkflowRepository(pool, store).Save(wf))
			},
			EndWorkflow: func(t *testing.T, id string) {
				_, err := pool.Exec(t.Context(), `UPDATE workflows SET state = 'cancelled' WHERE workflow_id = $1`, id)
				require.NoError(t, err)
			},
		}
	})
}
