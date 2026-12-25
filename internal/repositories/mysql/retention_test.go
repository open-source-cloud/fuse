package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestRetentionRepository(t *testing.T) {
	repotest.Retention(t, func(t *testing.T, store objectstore.ObjectStore) repotest.RetentionStores {
		db := openTestDB(t)
		return repotest.RetentionStores{
			Retention:  mysql.NewRetentionRepository(db, store),
			Orphans:    mysql.NewOrphanRepository(db),
			Graphs:     mysql.NewGraphRepository(db, store),
			Workflows:  mysql.NewWorkflowRepository(db, store),
			Journal:    mysql.NewJournalRepository(db, store),
			Traces:     mysql.NewTraceRepository(db, store),
			Awakeables: mysql.NewAwakeableRepository(db, store),
			Approvals:  mysql.NewApprovalRepository(db),
			Signals:    mysql.NewSignalRepository(db),
			Claims:     mysql.NewClaimRepository(db, time.Minute),
			Schedules:  mysql.NewScheduleRepository(db),
			Slots:      mysql.NewSlotRepository(db),
			Debounces:  mysql.NewDebounceRepository(db),
			SetAge: func(t *testing.T, workflowID string, age time.Duration) {
				_, err := db.ExecContext(t.Context(),
					`UPDATE workflows SET updated_at = NOW(6) - INTERVAL ? MICROSECOND WHERE workflow_id = ?`,
					age.Microseconds(), workflowID)
				require.NoError(t, err)
			},
			CountRows: func(t *testing.T, table string) (n int) {
				require.NoError(t, db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n))
				return n
			},
		}
	})
}
