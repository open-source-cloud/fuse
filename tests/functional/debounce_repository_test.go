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

func TestPostgresDebounceRepository(t *testing.T) {
	repotest.Debounces(t, func(t *testing.T) repotest.DebounceStores {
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
		return repotest.DebounceStores{
			Debounces: postgres.NewDebounceRepository(pool),
			Claims:    postgres.NewClaimRepository(pool, time.Minute),
			SaveWorkflow: func(t *testing.T, id string) {
				wf := internalworkflow.New(workflow.ID(id), graph, "default")
				require.NoError(t, postgres.NewWorkflowRepository(pool, store).Save(wf))
			},
			OrdersBySave: true,
			AgeWindows: func(t *testing.T, by time.Duration) {
				exec(t, `UPDATE debounce_windows SET first_at = first_at - INTERVAL '1 microsecond' * $1, start_at = start_at - INTERVAL '1 microsecond' * $1 WHERE is_open`, by.Microseconds())
			},
			AgeWorkflows: func(t *testing.T) {
				exec(t, `UPDATE workflows SET created_at = NOW() - INTERVAL '1 hour', claimed_at = NOW() - INTERVAL '1 hour'`)
			},
		}
	})
}
