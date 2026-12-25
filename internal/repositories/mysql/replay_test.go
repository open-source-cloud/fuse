package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestReplayRepository(t *testing.T) {
	repotest.Replay(t, func(t *testing.T, store objectstore.ObjectStore) repotest.ReplayStores {
		db := openTestDB(t)
		return repotest.ReplayStores{
			Replays:   mysql.NewReplayRepository(db, store),
			Retention: mysql.NewRetentionRepository(db, store),
			Graphs:    mysql.NewGraphRepository(db, store),
			Workflows: mysql.NewWorkflowRepository(db, store),
			Journal:   mysql.NewJournalRepository(db, store),
			AgeBatch: func(t *testing.T, batchID string, age time.Duration) {
				for _, query := range []string{
					`UPDATE replay_batches SET ended_at = ended_at - INTERVAL ? MICROSECOND WHERE batch_id = ?`,
					`UPDATE replay_batch_items SET claimed_at = claimed_at - INTERVAL ? MICROSECOND WHERE batch_id = ?`,
				} {
					_, err := db.ExecContext(t.Context(), query, age.Microseconds(), batchID)
					require.NoError(t, err)
				}
			},
			CountRows: func(t *testing.T, table string) (n int) {
				require.NoError(t, db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n))
				return n
			},
		}
	})
}
