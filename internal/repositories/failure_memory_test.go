package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestMemoryFailureRepository(t *testing.T) {
	repotest.Failures(t, repositories.NewMemoryFailureRepository(), func(*testing.T) workflow.ID { return workflow.NewID() })
}
