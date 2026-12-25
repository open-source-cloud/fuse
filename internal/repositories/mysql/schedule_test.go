package mysql_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestScheduleRepository(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repotest.Schedules(t, repotest.ScheduleStores{
		Schedules: mysql.NewScheduleRepository(db),
		Graphs:    mysql.NewGraphRepository(db, store),
		Workflows: mysql.NewWorkflowRepository(db, store),
	})
}
