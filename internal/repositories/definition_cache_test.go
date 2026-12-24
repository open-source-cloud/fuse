package repositories

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// countingStore counts the reads that reach the object store.
type countingStore struct {
	objectstore.ObjectStore
	gets int
}

func (s *countingStore) Get(ctx context.Context, key string) ([]byte, error) {
	s.gets++
	return s.ObjectStore.Get(ctx, key)
}

func TestDefinitionCache_ReadsAgainOnlyWhenTheRowChanged(t *testing.T) {
	store := &countingStore{ObjectStore: objectstore.NewMemoryObjectStore()}
	cache := NewDefinitionCache(store)
	saved := time.Now()
	require.NoError(t, store.Put(t.Context(), "a", []byte("one")))

	first, err := cache.Get(t.Context(), "a", saved)
	require.NoError(t, err)
	second, err := cache.Get(t.Context(), "a", saved.UTC())
	require.NoError(t, err)
	assert.Equal(t, "one", string(first))
	assert.Equal(t, "one", string(second))
	assert.Equal(t, 1, store.gets)

	// Another replica saves the definition: same key, later row.
	require.NoError(t, store.Put(t.Context(), "a", []byte("two")))
	changed, err := cache.Get(t.Context(), "a", saved.Add(time.Microsecond))
	require.NoError(t, err)
	assert.Equal(t, "two", string(changed))
	assert.Equal(t, 2, store.gets)
}

func TestDefinitionCache_DoesNotKeepAMissingDefinition(t *testing.T) {
	store := objectstore.NewMemoryObjectStore()
	cache := NewDefinitionCache(store)
	saved := time.Now()

	_, err := cache.Get(t.Context(), "a", saved)
	require.ErrorIs(t, err, objectstore.ErrObjectNotFound)

	require.NoError(t, store.Put(t.Context(), "a", []byte("one")))
	data, err := cache.Get(t.Context(), "a", saved)
	require.NoError(t, err)
	assert.Equal(t, "one", string(data))
}

func TestDefinitionCache_StaysWithinItsLimit(t *testing.T) {
	store := objectstore.NewMemoryObjectStore()
	cache := NewDefinitionCache(store)
	cache.maxBytes = 10
	for _, key := range []string{"a", "b", "c", "a"} {
		require.NoError(t, store.Put(t.Context(), key, []byte("1234")))
		_, err := cache.Get(t.Context(), key, time.Now())
		require.NoError(t, err)
		assert.LessOrEqual(t, cache.bytes, 10)
	}
	assert.Len(t, cache.entries, 2)

	require.NoError(t, store.Put(t.Context(), "big", make([]byte, 11)))
	data, err := cache.Get(t.Context(), "big", time.Now())
	require.NoError(t, err)
	assert.Len(t, data, 11)
	assert.NotContains(t, cache.entries, "big")
	assert.Equal(t, 8, cache.bytes)
}

func TestDefinitionCache_GetAll_KeepsOrderAndMarksMissing(t *testing.T) {
	store := objectstore.NewMemoryObjectStore()
	require.NoError(t, store.Put(t.Context(), "a", []byte("one")))
	require.NoError(t, store.Put(t.Context(), "c", []byte("three")))

	got, err := NewDefinitionCache(store).GetAll(t.Context(), []DefinitionRef{{Key: "a"}, {Key: "b"}, {Key: "c"}})

	require.NoError(t, err)
	assert.Equal(t, [][]byte{[]byte("one"), nil, []byte("three")}, got)
}
