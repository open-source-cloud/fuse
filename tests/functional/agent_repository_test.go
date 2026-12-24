//go:build functional

package functional_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestPostgresAgentRepository(t *testing.T) {
	repotest.AgentSessions(t, func(t *testing.T) repositories.AgentRepository {
		return postgres.NewAgentRepository(setupTestPool(t))
	})
	pool := setupTestPool(t)
	store := testObjectStore()
	ensureWorkflow := pgEnsureWorkflow(postgres.NewWorkflowRepository(pool, store), postgres.NewGraphRepository(pool, store))
	repo := postgres.NewAgentRepository(pool)
	newWorkflow := func(t *testing.T) workflow.ID {
		id := workflow.NewID()
		ensureWorkflow(t, id.String())
		return id
	}
	repotest.Agents(t, repo, newWorkflow)
	repotest.Conversations(t, repo, newWorkflow)
	repotest.Memories(t, repo)
}
