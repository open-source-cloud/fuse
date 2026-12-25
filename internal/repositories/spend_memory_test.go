package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestMemorySpendRepository(t *testing.T) {
	repotest.Spend(t, repositories.NewMemorySpendRepository(), func(*testing.T) workflow.ID { return workflow.NewID() })
}

func TestMemorySpendRepository_Reports(t *testing.T) {
	workflows := repositories.NewMemoryWorkflowRepository()
	repo := repositories.NewMemorySpendRepository().WithMetadataOf(workflows)
	repotest.SpendReports(t, repo, repotest.RunWith(workflows, func(*testing.T, *internalworkflow.Graph) {}))
}
