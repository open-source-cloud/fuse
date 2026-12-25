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

func TestPostgresReplayRepository(t *testing.T) {
	repotest.Replay(t, func(t *testing.T, store objectstore.ObjectStore) repotest.ReplayStores {
		pool := setupTestPool(t)
		return repotest.ReplayStores{
			Replays:   postgres.NewReplayRepository(pool, store),
			Retention: postgres.NewRetentionRepository(pool, store),
			Graphs:    postgres.NewGraphRepository(pool, store),
			Workflows: postgres.NewWorkflowRepository(pool, store),
			Journal:   postgres.NewJournalRepository(pool, store),
			AgeBatch: func(t *testing.T, batchID string, age time.Duration) {
				for _, query := range []string{
					`UPDATE replay_batches SET ended_at = ended_at - $1::bigint * INTERVAL '1 microsecond' WHERE batch_id = $2`,
					`UPDATE replay_batch_items SET claimed_at = claimed_at - $1::bigint * INTERVAL '1 microsecond' WHERE batch_id = $2`,
				} {
					_, err := pool.Exec(t.Context(), query, age.Microseconds(), batchID)
					require.NoError(t, err)
				}
			},
			CountRows: func(t *testing.T, table string) (n int) {
				require.NoError(t, pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n))
				return n
			},
		}
	})
}
