package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestSlotRepository(t *testing.T) {
	repotest.Slots(t, func(t *testing.T) repotest.SlotStores {
		db := openTestDB(t)
		store := objectstore.NewMemoryObjectStore()
		graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
		require.NoError(t, err)
		require.NoError(t, mysql.NewGraphRepository(db, store).Save(graph))
		exec := func(t *testing.T, query string, args ...any) {
			t.Helper()
			_, err := db.ExecContext(t.Context(), query, args...)
			require.NoError(t, err)
		}
		return repotest.SlotStores{
			Slots:  mysql.NewSlotRepository(db),
			Claims: mysql.NewClaimRepository(db, time.Minute),
			SaveWorkflow: func(t *testing.T, id string) {
				require.NoError(t, mysql.NewWorkflowRepository(db, store).Save(workflow.New(pkgwf.ID(id), graph, "default")))
			},
			EndWorkflow: func(t *testing.T, id string) {
				exec(t, `UPDATE workflows SET state = 'finished' WHERE workflow_id = ?`, id)
			},
			AgeWorkflows: func(t *testing.T) {
				exec(t, `UPDATE workflows SET created_at = NOW(6) - INTERVAL 1 HOUR, claimed_at = NOW(6) - INTERVAL 1 HOUR`)
			},
			AgeQueue: func(t *testing.T, by time.Duration) {
				exec(t, `UPDATE concurrency_slots SET turn_at = turn_at - INTERVAL ? MICROSECOND`, by.Microseconds())
			},
		}
	})
}
