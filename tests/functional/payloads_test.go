//go:build functional

package functional_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

func TestPostgresPayloadsInRows(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	workflows := postgres.NewWorkflowRepository(pool, store)
	id := workflow.NewID().String()
	pgEnsureWorkflow(workflows, postgres.NewGraphRepository(pool, store))(t, id)
	repotest.PayloadsInRows(t, repotest.PayloadStores{
		Workflows: workflows,
		Journal:   postgres.NewJournalRepository(pool, store),
		Traces:    postgres.NewTraceRepository(pool, store),
		Exec: func(t *testing.T, statement string) {
			t.Helper()
			_, err := pool.Exec(t.Context(), statement)
			require.NoError(t, err)
		},
	}, id)
}
