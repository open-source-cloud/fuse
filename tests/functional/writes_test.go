//go:build functional

package functional_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestPostgresWrites(t *testing.T) {
	db := setupTestPool(t)
	store := objectstore.NewMemoryObjectStore()
	graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	require.NoError(t, postgres.NewGraphRepository(db, store).Save(graph))

	for name, writer := range map[string]*repositories.BatchWriter{"alone": nil, "in batches": postgres.NewBatchWriter(db, 2)} {
		t.Run(name, func(t *testing.T) {
			options := []repositories.StoreOption{repositories.WithRowPayloads(repotest.RowLimit), repositories.WithBatchWriter(writer)}
			repotest.Writes(t, repotest.WriteStores{
				Workflows: postgres.NewWorkflowRepository(db, store, options...),
				Journal:   postgres.NewJournalRepository(db, store, options...),
				Traces:    postgres.NewTraceRepository(db, store, options...),
				Claims:    postgres.NewClaimRepository(db, time.Hour),
				Objects:   store,
			}, graph)
		})
	}
}
