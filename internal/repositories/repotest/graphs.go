package repotest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

var disabledAt = time.Date(2030, 3, 1, 10, 0, 0, 123456000, time.UTC)

// SchemaState checks how a GraphRepository turns schemas off and on, and deletes them.
func SchemaState(t *testing.T, repo repositories.GraphRepository) {
	t.Helper()
	off := workflow.Disabled{At: disabledAt, Reason: "the source changed"}

	t.Run("off until it is turned on", func(t *testing.T) {
		id := saveSchema(t, repo)
		assert.Nil(t, stateOf(t, repo, id))

		require.NoError(t, repo.Disable(id, off))
		require.NoError(t, repo.Disable(id, workflow.Disabled{At: disabledAt.Add(time.Hour), Reason: "again"}))
		assert.Equal(t, &off, stateOf(t, repo, id), "the first time and reason stay")

		require.NoError(t, repo.Enable(id))
		assert.Nil(t, stateOf(t, repo, id))
	})

	t.Run("a new version stays off", func(t *testing.T) {
		id := saveSchema(t, repo)
		require.NoError(t, repo.Disable(id, off))

		graph, err := repo.FindByID(id)
		require.NoError(t, err)
		require.NoError(t, repo.Save(graph))

		assert.Equal(t, &off, stateOf(t, repo, id))
	})

	t.Run("deleted keeps its versions", func(t *testing.T) {
		id := saveSchema(t, repo)
		require.NoError(t, repo.Disable(id, off))

		require.NoError(t, repo.Delete(id, disabledAt))

		_, err := repo.FindByID(id)
		require.ErrorIs(t, err, repositories.ErrGraphNotFound)
		assert.Nil(t, listed(t, repo, id))
		_, err = repo.FindByIDAndVersion(id, 1)
		require.NoError(t, err)
		history, err := repo.GetVersionHistory(id)
		require.NoError(t, err)
		assert.Equal(t, 1, history.ActiveVersion)
		graph, err := repositories.FindGraphForExecution(repo, id)
		require.NoError(t, err)
		assert.Equal(t, id, graph.ID())
	})

	t.Run("saved again after it was deleted", func(t *testing.T) {
		id := saveSchema(t, repo)
		graph, err := repo.FindByID(id)
		require.NoError(t, err)
		require.NoError(t, repo.Disable(id, off))
		require.NoError(t, repo.Delete(id, disabledAt))

		require.NoError(t, repo.Save(graph))

		assert.Nil(t, stateOf(t, repo, id), "it comes back turned on")
	})

	t.Run("a schema that does not exist", func(t *testing.T) {
		require.NoError(t, repo.Disable("missing", off))
		require.NoError(t, repo.Delete("missing", disabledAt))
		_, err := repo.FindByID("missing")
		require.ErrorIs(t, err, repositories.ErrGraphNotFound)
		_, err = repositories.FindGraphForExecution(repo, "missing")
		assert.ErrorIs(t, err, repositories.ErrGraphNotFound)
	})
}

func saveSchema(t *testing.T, repo repositories.GraphRepository) string {
	t.Helper()
	schema := mocks.SmallTestGraphSchema()
	schema.ID = "state-" + pkgwf.NewID().String()
	graph, err := workflow.NewGraph(schema)
	require.NoError(t, err)
	require.NoError(t, repo.Save(graph))
	require.NoError(t, repo.SaveVersion(&workflow.SchemaVersion{
		SchemaID: schema.ID, Version: 1, Schema: *schema, CreatedAt: disabledAt, IsActive: true,
	}))
	return schema.ID
}

// stateOf returns the state of a schema, which must be the same when it is read alone and in the list.
func stateOf(t *testing.T, repo repositories.GraphRepository, id string) *workflow.Disabled {
	t.Helper()
	graph, err := repo.FindByID(id)
	require.NoError(t, err)
	item := listed(t, repo, id)
	require.NotNil(t, item)
	assert.Equal(t, graph.Disabled(), item.Disabled)
	return graph.Disabled()
}

func listed(t *testing.T, repo repositories.GraphRepository, id string) *repositories.GraphSchemaListItem {
	t.Helper()
	items, err := repo.List()
	require.NoError(t, err)
	for _, item := range items {
		if item.SchemaID == id {
			return &item
		}
	}
	return nil
}
