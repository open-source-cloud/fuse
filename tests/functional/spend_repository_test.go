//go:build functional

package functional_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestPostgresSpendRepository(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	ensureWorkflow := pgEnsureWorkflow(postgres.NewWorkflowRepository(pool, store), postgres.NewGraphRepository(pool, store))
	repotest.Spend(t, postgres.NewSpendRepository(pool), func(t *testing.T) workflow.ID {
		id := workflow.NewID()
		ensureWorkflow(t, id.String())
		return id
	})
}
