//go:build functional

package functional_test

import (
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/require"
)

func TestPostgresRetentionRepository(t *testing.T) {
	repotest.Retention(t, func(t *testing.T, store objectstore.ObjectStore) repotest.RetentionStores {
		pool := setupTestPool(t)
		// The signals of other tests are not in the list setupTestPool empties.
		_, err := pool.Exec(t.Context(), "TRUNCATE TABLE workflow_signals")
		require.NoError(t, err)
		return repotest.RetentionStores{
			Retention:  postgres.NewRetentionRepository(pool, store),
			Orphans:    postgres.NewOrphanRepository(pool),
			Graphs:     postgres.NewGraphRepository(pool, store),
			Workflows:  postgres.NewWorkflowRepository(pool, store),
			Journal:    postgres.NewJournalRepository(pool, store),
			Traces:     postgres.NewTraceRepository(pool, store),
			Awakeables: postgres.NewAwakeableRepository(pool, store),
			Approvals:  postgres.NewApprovalRepository(pool),
			Signals:    postgres.NewSignalRepository(pool),
			Claims:     postgres.NewClaimRepository(pool, time.Minute),
			Schedules:  postgres.NewScheduleRepository(pool),
			Slots:      postgres.NewSlotRepository(pool),
			Debounces:  postgres.NewDebounceRepository(pool),
			SetAge: func(t *testing.T, workflowID string, age time.Duration) {
				_, err := pool.Exec(t.Context(),
					`UPDATE workflows SET updated_at = NOW() - $1::bigint * INTERVAL '1 microsecond' WHERE workflow_id = $2`,
					age.Microseconds(), workflowID)
				require.NoError(t, err)
			},
			CountRows: func(t *testing.T, table string) (n int) {
				require.NoError(t, pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n))
				return n
			},
		}
	})
}
