package mysql_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestWorkerTaskRepository(t *testing.T) {
	repotest.WorkerTasks(t, func(t *testing.T) repotest.WorkerTaskStores {
		db := openTestDB(t)
		return repotest.WorkerTaskStores{
			Tasks:        mysql.NewWorkerTaskRepository(db),
			Signals:      mysql.NewSignalRepository(db),
			SaveWorkflow: func(t *testing.T, id string) { saveWorkflow(t, db, objectstore.NewMemoryObjectStore(), id) },
			EndWorkflow: func(t *testing.T, id string) {
				_, err := db.ExecContext(t.Context(), `UPDATE workflows SET state = 'cancelled' WHERE workflow_id = ?`, id)
				require.NoError(t, err)
			},
		}
	})
}
