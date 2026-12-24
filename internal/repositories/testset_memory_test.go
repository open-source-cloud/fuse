package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestMemoryTestSetRepository(t *testing.T) {
	repotest.TestSets(t, repositories.NewMemoryTestSetRepository())
}
