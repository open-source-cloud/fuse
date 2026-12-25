//go:build functional

package functional_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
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

func TestPostgresSpendRepository_Reports(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	repotest.SpendReports(t, postgres.NewSpendRepository(pool), repotest.RunWith(postgres.NewWorkflowRepository(pool, store), func(t *testing.T, graph *internalworkflow.Graph) {
		require.NoError(t, postgres.NewGraphRepository(pool, store).Save(graph))
	}))
}
