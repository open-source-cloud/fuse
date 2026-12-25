package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestWrites(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	require.NoError(t, mysql.NewGraphRepository(db, store).Save(graph))

	for name, writer := range map[string]*repositories.BatchWriter{"alone": nil, "in batches": mysql.NewBatchWriter(db, 2)} {
		t.Run(name, func(t *testing.T) {
			options := []repositories.StoreOption{repositories.WithRowPayloads(repotest.RowLimit), repositories.WithBatchWriter(writer)}
			repotest.Writes(t, repotest.WriteStores{
				Workflows: mysql.NewWorkflowRepository(db, store, options...),
				Journal:   mysql.NewJournalRepository(db, store, options...),
				Traces:    mysql.NewTraceRepository(db, store, options...),
				Claims:    mysql.NewClaimRepository(db, time.Hour),
				Objects:   store,
			}, graph)
		})
	}
}
