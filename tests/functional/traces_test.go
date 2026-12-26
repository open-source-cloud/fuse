//go:build functional

package functional_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestPostgresTraces(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	id := workflow.NewID().String()
	pgEnsureWorkflow(postgres.NewWorkflowRepository(pool, store), postgres.NewGraphRepository(pool, store))(t, id)

	repotest.Traces(t, postgres.NewJournalRepository(pool, store), postgres.NewTraceRepository(pool, store), id)
}
