//go:build functional

package functional_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestPostgresTestSetRepository(t *testing.T) {
	repotest.TestSets(t, postgres.NewTestSetRepository(setupTestPool(t)))
}
