package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestGraphRepository_SaveFindAndVersions(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewGraphRepository(db, store)
	graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)

	require.NoError(t, repo.Save(graph))
	require.NoError(t, repo.Save(graph)) // upsert replaces tags, metadata and nodes
	found, err := repo.FindByID(graph.ID())
	require.NoError(t, err)
	list, err := repo.List()
	require.NoError(t, err)

	assert.Equal(t, graph.ID(), found.ID())
	require.Len(t, list, 1)
	assert.Equal(t, graph.ID(), list[0].SchemaID)

	schema := graph.Schema()
	for version := 1; version <= 2; version++ {
		require.NoError(t, repo.SaveVersion(&workflow.SchemaVersion{
			SchemaID: graph.ID(), Version: version, Schema: schema,
			CreatedAt: time.Now(), CreatedBy: "tester", IsActive: true,
		}))
	}
	versions, err := repo.ListVersions(graph.ID())
	require.NoError(t, err)
	require.Len(t, versions, 2)
	assert.False(t, versions[0].IsActive)
	assert.True(t, versions[1].IsActive)
	assert.Equal(t, "tester", versions[1].CreatedBy)

	require.NoError(t, repo.SetActiveVersion(graph.ID(), 1))
	history, err := repo.GetVersionHistory(graph.ID())
	require.NoError(t, err)
	assert.Equal(t, 1, history.ActiveVersion)
	assert.Equal(t, 2, history.LatestVersion)
	assert.Equal(t, 2, history.TotalVersions)

	_, err = repo.FindByID("missing")
	assert.ErrorIs(t, err, repositories.ErrGraphNotFound)
	_, err = repo.FindByIDAndVersion(graph.ID(), 9)
	assert.ErrorIs(t, err, repositories.ErrSchemaVersionNotFound)
}
