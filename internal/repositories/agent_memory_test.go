package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestMemoryAgentRepository(t *testing.T) {
	repotest.AgentSessions(t, func(*testing.T) repositories.AgentRepository {
		return repositories.NewMemoryAgentRepository()
	})
	repo := repositories.NewMemoryAgentRepository()
	newWorkflow := func(*testing.T) workflow.ID {
		return workflow.NewID()
	}
	repotest.Agents(t, repo, newWorkflow)
	repotest.Conversations(t, repo, newWorkflow)
	repotest.Memories(t, repo)
}
