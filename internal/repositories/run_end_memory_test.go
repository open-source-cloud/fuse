package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestMemoryRunEndRepository(t *testing.T) {
	repotest.RunEnds(t, repositories.NewMemoryRunEndRepository(), func(*testing.T) workflow.ID { return workflow.NewID() })
}
