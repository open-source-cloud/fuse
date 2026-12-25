package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

func TestMemoryWorkflowRepository_Lists(t *testing.T) {
	repotest.Runs(t, repositories.NewMemoryWorkflowRepository(), repositories.NewMemoryTraceRepository(), func(*testing.T, *workflow.Graph) {})
}
