//go:build functional

package functional_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestPostgresScheduleRepository(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	repotest.Schedules(t, repotest.ScheduleStores{
		Schedules: postgres.NewScheduleRepository(pool),
		Graphs:    postgres.NewGraphRepository(pool, store),
		Workflows: postgres.NewWorkflowRepository(pool, store),
	})
}
