package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestMemoryAwakeableRepository_WaitsWithAKey(t *testing.T) {
	repotest.Awakeables(t, repositories.NewMemoryAwakeableRepository(), func(*testing.T, string) workflow.ID { return workflow.NewID() }, nil)
}
