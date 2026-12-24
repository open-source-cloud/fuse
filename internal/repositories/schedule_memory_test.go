package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestMemoryScheduleRepository(t *testing.T) {
	workflows := repositories.NewMemoryWorkflowRepository()
	repotest.Schedules(t, repotest.ScheduleStores{
		Schedules: repositories.NewMemoryScheduleRepository(workflows),
		Graphs:    repositories.NewMemoryGraphRepository(),
		Workflows: workflows,
	})
}
