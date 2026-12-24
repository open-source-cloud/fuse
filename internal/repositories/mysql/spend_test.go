package mysql_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestSpendRepository(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repotest.Spend(t, mysql.NewSpendRepository(db), func(t *testing.T) pkgwf.ID {
		id := pkgwf.NewID()
		saveWorkflow(t, db, store, id.String())
		return id
	})
}
