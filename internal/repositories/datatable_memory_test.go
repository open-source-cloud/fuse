package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestMemoryDataTableRepository(t *testing.T) {
	repotest.DataTables(t, repositories.NewMemoryDataTableRepository())
}
