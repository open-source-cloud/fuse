package repositories

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// slowStore takes a second for each write, and fails the ones named in failing.
type slowStore struct {
	objectstore.ObjectStore
	failing string
}

func (s slowStore) Put(ctx context.Context, key string, data []byte) error {
	time.Sleep(time.Second)
	if key == s.failing {
		return errors.New("refused")
	}
	return s.ObjectStore.Put(ctx, key, data)
}

func TestPayloadBatch_StoresAtTheSameTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := slowStore{ObjectStore: objectstore.NewMemoryObjectStore()}
		batch := NewPayloadBatch(store, 0)
		for _, key := range []string{"a", "b", "c"} {
			ref, err := batch.Add(key, map[string]any{"key": key})
			require.NoError(t, err)
			assert.Equal(t, key, *ref.Key)
			assert.Nil(t, ref.Row)
		}

		start := time.Now()
		require.NoError(t, batch.Store(t.Context()))

		assert.Equal(t, time.Second, time.Since(start))
		data, err := store.Get(t.Context(), "b")
		require.NoError(t, err)
		assert.JSONEq(t, `{"key":"b"}`, string(data))
	})
}

func TestPayloadBatch_ReturnsAFailedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		batch := NewPayloadBatch(slowStore{ObjectStore: objectstore.NewMemoryObjectStore(), failing: "b"}, 0)
		for _, key := range []string{"a", "b"} {
			_, err := batch.Add(key, key)
			require.NoError(t, err)
		}

		assert.ErrorContains(t, batch.Store(t.Context()), `put "b": the storage did not take the write: refused`)
	})
}
