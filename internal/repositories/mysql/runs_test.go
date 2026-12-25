package mysql_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestWorkflowRepository_Lists(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repotest.Runs(t, mysql.NewWorkflowRepository(db, store), mysql.NewTraceRepository(db, store), func(t *testing.T, graph *workflow.Graph) {
		require.NoError(t, mysql.NewGraphRepository(db, store).Save(graph))
	})
}
