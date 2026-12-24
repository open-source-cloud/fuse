package mysql_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestWorkflowRepository_Accept(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	graph := saveWorkflow(t, db, store, pkgwf.NewID().String()).Graph()
	repotest.Accept(t, mysql.NewWorkflowRepository(db, store), mysql.NewJournalRepository(db, store), graph)
	repotest.AcceptOnce(t, mysql.NewWorkflowRepository(db, store), mysql.NewJournalRepository(db, store), graph)
}
