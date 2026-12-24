package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestMemoryApprovalRepository(t *testing.T) {
	repotest.Approvals(t, repositories.NewMemoryApprovalRepository(), func(*testing.T) workflow.ID {
		return workflow.NewID()
	})
}
