package mysql_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestAgentRepository(t *testing.T) {
	repotest.AgentSessions(t, func(t *testing.T) repositories.AgentRepository {
		return mysql.NewAgentRepository(openTestDB(t))
	})
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewAgentRepository(db)
	newWorkflow := func(t *testing.T) pkgwf.ID {
		id := pkgwf.NewID()
		saveWorkflow(t, db, store, id.String())
		return id
	}
	repotest.Agents(t, repo, newWorkflow)
	repotest.Conversations(t, repo, newWorkflow)
	repotest.Memories(t, repo)
}
