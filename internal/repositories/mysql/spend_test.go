package mysql_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/workflow"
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

func TestSpendRepository_Reports(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repotest.SpendReports(t, mysql.NewSpendRepository(db), repotest.RunWith(mysql.NewWorkflowRepository(db, store), func(t *testing.T, graph *workflow.Graph) {
		require.NoError(t, mysql.NewGraphRepository(db, store).Save(graph))
	}))
}
