//go:build functional

package functional_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

func TestPostgresWorkflowRepository_Lists(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	repotest.Runs(t, postgres.NewWorkflowRepository(pool, store), postgres.NewTraceRepository(pool, store), func(t *testing.T, graph *workflow.Graph) {
		require.NoError(t, postgres.NewGraphRepository(pool, store).Save(graph))
	})
}
