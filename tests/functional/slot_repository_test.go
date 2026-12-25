//go:build functional

package functional_test

import (
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

func TestPostgresSlotRepository(t *testing.T) {
	repotest.Slots(t, func(t *testing.T) repotest.SlotStores {
		pool := setupTestPool(t)
		store := testObjectStore()
		graph, err := internalworkflow.NewGraph(mocks.SmallTestGraphSchema())
		require.NoError(t, err)
		require.NoError(t, postgres.NewGraphRepository(pool, store).Save(graph))
		exec := func(t *testing.T, query string, args ...any) {
			t.Helper()
			_, err := pool.Exec(t.Context(), query, args...)
			require.NoError(t, err)
		}
		return repotest.SlotStores{
			Slots:  postgres.NewSlotRepository(pool),
			Claims: postgres.NewClaimRepository(pool, time.Minute),
			SaveWorkflow: func(t *testing.T, id string) {
				wf := internalworkflow.New(workflow.ID(id), graph, "default")
				require.NoError(t, postgres.NewWorkflowRepository(pool, store).Save(wf))
			},
			EndWorkflow: func(t *testing.T, id string) {
				exec(t, `UPDATE workflows SET state = 'finished' WHERE workflow_id = $1`, id)
			},
			AgeWorkflows: func(t *testing.T) {
				exec(t, `UPDATE workflows SET created_at = NOW() - INTERVAL '1 hour', claimed_at = NOW() - INTERVAL '1 hour'`)
			},
			AgeQueue: func(t *testing.T, by time.Duration) {
				exec(t, `UPDATE concurrency_slots SET turn_at = turn_at - INTERVAL '1 microsecond' * $1`, by.Microseconds())
			},
		}
	})
}
