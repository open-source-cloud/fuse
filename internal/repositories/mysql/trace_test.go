package mysql_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestTraceRepository(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	saveWorkflow(t, db, store, "wf-t")

	repotest.Traces(t, mysql.NewJournalRepository(db, store), mysql.NewTraceRepository(db, store), "wf-t")
}
