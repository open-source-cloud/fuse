package repositories_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestLoadJournalPayloads(t *testing.T) {
	kept, gone := "kept.json", "gone.json"
	store := objectstore.NewMemoryObjectStore()
	require.NoError(t, store.Put(t.Context(), kept, []byte(`{"from":"bucket"}`)))

	t.Run("reads the row before the object store", func(t *testing.T) {
		entries := []workflow.JournalEntry{{Sequence: 1}, {Sequence: 2}}

		err := repositories.LoadJournalPayloads(t.Context(), store, entries, []repositories.JournalPayloads{
			{Input: repositories.StoredPayload{Row: []byte(`{"from":"row"}`), Key: &gone}, Data: repositories.StoredPayload{Key: &kept}},
			{},
		})

		require.NoError(t, err)
		assert.Equal(t, map[string]any{"from": "row"}, entries[0].Input)
		assert.Equal(t, map[string]any{"from": "bucket"}, entries[0].Data)
		assert.Equal(t, workflow.JournalEntry{Sequence: 2}, entries[1])
	})

	t.Run("a missing object is an error for a run and a gap for a reader", func(t *testing.T) {
		entries := []workflow.JournalEntry{{Sequence: 1}}
		payloads := []repositories.JournalPayloads{{Input: repositories.StoredPayload{Key: &gone}, Data: repositories.StoredPayload{Key: &kept}}}

		require.ErrorIs(t, repositories.LoadJournalPayloads(t.Context(), store, entries, payloads), objectstore.ErrObjectNotFound)
		require.NoError(t, repositories.LoadJournalPayloadsLeft(t.Context(), store, entries, payloads))

		assert.Nil(t, entries[0].Input)
		assert.Equal(t, map[string]any{"from": "bucket"}, entries[0].Data)
	})
}
