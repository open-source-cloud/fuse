package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestMemoryWorkerTaskRepository(t *testing.T) {
	repotest.WorkerTasks(t, func(*testing.T) repotest.WorkerTaskStores {
		ended := make(map[workflow.ID]bool)
		return repotest.WorkerTaskStores{
			Tasks:        repositories.NewMemoryWorkerTaskRepository(func(id workflow.ID) bool { return ended[id] }),
			SaveWorkflow: func(*testing.T, string) {},
			EndWorkflow:  func(_ *testing.T, id string) { ended[workflow.ID(id)] = true },
		}
	})
}
