package repotest

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// DataModels checks a DataModelRepository that starts empty.
func DataModels(t *testing.T, repo repositories.DataModelRepository) {
	t.Helper()
	add := func(t *testing.T, id, schema string) *datamodel.Model {
		t.Helper()
		m := &datamodel.Model{ID: id, Title: "Title of " + schema, Description: "Açaí", Schema: json.RawMessage(schema)}
		require.NoError(t, repo.Add(m))
		return m
	}

	t.Run("versions", func(t *testing.T) {
		first := add(t, "customer", `{"title":"1"}`)
		second := add(t, "customer", `{"title":"2"}`)
		add(t, "account", `{}`)

		assert.Equal(t, 1, first.Version)
		assert.Equal(t, 2, second.Version)
		latest, err := repo.Find("customer", 0)
		require.NoError(t, err)
		assert.Equal(t, second, latest)
		pinned, err := repo.Find("customer", 1)
		require.NoError(t, err)
		assert.Equal(t, first, pinned)

		all, err := repo.List()
		require.NoError(t, err)
		require.Len(t, all, 2)
		assert.Equal(t, "account", all[0].ID)
		assert.Equal(t, 2, all[1].Version)
		assert.Empty(t, all[1].Schema)
		versions, err := repo.ListVersions("customer")
		require.NoError(t, err)
		require.Len(t, versions, 2)
		assert.Equal(t, 2, versions[0].Version)
		assert.WithinDuration(t, time.Now(), versions[1].CreatedAt, time.Minute)
	})

	t.Run("not found", func(t *testing.T) {
		_, err := repo.Find("missing", 0)
		require.ErrorIs(t, err, datamodel.ErrNotFound)
		_, err = repo.Find("customer", 3)
		require.ErrorIs(t, err, datamodel.ErrNotFound)
		_, err = repo.ListVersions("missing")
		require.ErrorIs(t, err, datamodel.ErrNotFound)
		assert.ErrorIs(t, repo.Delete("missing"), datamodel.ErrNotFound)
	})

	t.Run("saves at the same time get different versions", func(t *testing.T) {
		const saves = 8
		var wg sync.WaitGroup
		errs := make([]error, saves)
		for i := range saves {
			wg.Go(func() {
				errs[i] = repo.Add(&datamodel.Model{ID: "busy", Schema: json.RawMessage(`{}`)})
			})
		}
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
		latest, err := repo.Find("busy", 0)
		require.NoError(t, err)
		assert.Equal(t, saves, latest.Version)
	})

	t.Run("delete", func(t *testing.T) {
		require.NoError(t, repo.Delete("customer"))

		_, err := repo.Find("customer", 0)
		require.ErrorIs(t, err, datamodel.ErrNotFound)
		_, err = repo.Find("account", 0)
		require.NoError(t, err)
		assert.Equal(t, 1, add(t, "customer", `{}`).Version)
	})
}
