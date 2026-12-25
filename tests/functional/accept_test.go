//go:build functional

package functional_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestPostgresWorkflowRepository_Accept(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	graph := newTestWorkflowWithID(t, workflow.NewID()).Graph()
	require.NoError(t, postgres.NewGraphRepository(pool, store).Save(graph))
	repotest.Accept(t, postgres.NewWorkflowRepository(pool, store), postgres.NewJournalRepository(pool, store), graph)
	repotest.AcceptOnce(t, postgres.NewWorkflowRepository(pool, store), postgres.NewJournalRepository(pool, store), graph)
}
