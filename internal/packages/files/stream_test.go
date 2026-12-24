package files_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDropped = errors.New("connection dropped")

// droppingStore breaks each connection after `every` bytes, `drops` times.
type droppingStore struct {
	*objectstore.MemoryObjectStore
	every, drops int
	opens        int
}

func (d *droppingStore) Open(ctx context.Context, key string, offset int64) (io.ReadCloser, error) {
	d.opens++
	body, err := d.MemoryObjectStore.Open(ctx, key, offset)
	if err != nil || d.drops == 0 {
		return body, err
	}
	d.drops--
	return io.NopCloser(io.MultiReader(io.LimitReader(body, int64(d.every)), iotest.ErrReader(errDropped))), nil
}

func TestStream_ReadGoesOnAfterDroppedConnections(t *testing.T) {
	store := &droppingStore{MemoryObjectStore: objectstore.NewMemoryObjectStore(), every: 7, drops: 20}
	f := files.New(store)
	data := bytes.Repeat([]byte("0123456789"), 100)
	key, err := f.PutStream(t.Context(), "a", bytes.NewReader(data))
	require.NoError(t, err)

	body, err := f.Open(t.Context(), key)
	require.NoError(t, err)
	got, err := io.ReadAll(body)

	require.NoError(t, err)
	assert.Equal(t, data, got)
	assert.Equal(t, 21, store.opens)
}

func TestStream_ReadGivesUpWithoutProgress(t *testing.T) {
	store := &droppingStore{MemoryObjectStore: objectstore.NewMemoryObjectStore(), every: 0, drops: 1000}
	f := files.New(store)
	_, err := f.PutStream(t.Context(), "a", bytes.NewReader([]byte("x")))
	require.NoError(t, err)

	body, err := f.Open(t.Context(), "a")
	require.NoError(t, err)
	_, err = io.ReadAll(body)

	require.ErrorIs(t, err, errDropped)
	assert.Less(t, store.opens, 10)
}

func TestStream_LimitIsSeparateFromWholeFiles(t *testing.T) {
	f := files.New(objectstore.NewMemoryObjectStore()).WithMaxSize(1).WithMaxStreamSize(4)

	_, fits := f.PutStream(t.Context(), "a", bytes.NewReader([]byte("1234")))
	_, over := f.PutStream(t.Context(), "b", bytes.NewReader([]byte("12345")))
	_, small := f.WithMaxStreamSize(3).Open(t.Context(), "a")
	_, missing := f.Open(t.Context(), "b")

	require.NoError(t, fits)
	require.ErrorIs(t, over, files.ErrTooLarge)
	require.ErrorIs(t, small, files.ErrTooLarge)
	require.ErrorIs(t, missing, files.ErrNotFound, "nothing is stored past the limit")
}
