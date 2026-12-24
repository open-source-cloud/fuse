package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestMemoryDataModelRepository(t *testing.T) {
	repotest.DataModels(t, repositories.NewMemoryDataModelRepository())
}
