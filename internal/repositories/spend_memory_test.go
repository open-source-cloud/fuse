package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestMemorySpendRepository(t *testing.T) {
	repotest.Spend(t, repositories.NewMemorySpendRepository(), func(*testing.T) workflow.ID { return workflow.NewID() })
}
