package mysql_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestRunEndRepository(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repotest.RunEnds(t, mysql.NewRunEndRepository(db), func(t *testing.T) pkgwf.ID {
		id := pkgwf.NewID()
		saveWorkflow(t, db, store, id.String())
		return id
	})
}
