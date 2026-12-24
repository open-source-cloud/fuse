package objectstore_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/iotest"
	"time"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testObjectStore runs the full behavioral contract against any ObjectStore implementation.
func testObjectStore(t *testing.T, store objectstore.ObjectStore) {
	t.Helper()
	ctx := context.Background()

	t.Run("Put and Get", func(t *testing.T) {
		// Arrange
		key := "test/put-get.json"
		data := []byte(`{"hello":"world"}`)

		// Act
		err := store.Put(ctx, key, data)
		require.NoError(t, err)

		got, err := store.Get(ctx, key)

		// Assert
		require.NoError(t, err)
		assert.Equal(t, data, got)
	})

	t.Run("Get returns ErrObjectNotFound for missing key", func(t *testing.T) {
		// Act
		_, err := store.Get(ctx, "nonexistent/key.json")

		// Assert
		assert.ErrorIs(t, err, objectstore.ErrObjectNotFound)
	})

	t.Run("PutStream and Open", func(t *testing.T) { testStreamer(t, store) })

	t.Run("Put overwrites existing key", func(t *testing.T) {
		// Arrange
		key := "test/overwrite.json"
		require.NoError(t, store.Put(ctx, key, []byte("first")))

		// Act
		require.NoError(t, store.Put(ctx, key, []byte("second")))
		got, err := store.Get(ctx, key)

		// Assert
		require.NoError(t, err)
		assert.Equal(t, []byte("second"), got)
	})

	t.Run("Delete removes the object", func(t *testing.T) {
		// Arrange
		key := "test/delete.json"
		require.NoError(t, store.Put(ctx, key, []byte("to-delete")))

		// Act
		err := store.Delete(ctx, key)
		require.NoError(t, err)

		// Assert
		_, err = store.Get(ctx, key)
		assert.ErrorIs(t, err, objectstore.ErrObjectNotFound)
	})

	t.Run("Delete is idempotent for missing key", func(t *testing.T) {
		// Act
		err := store.Delete(ctx, "nonexistent/to-delete.json")

		// Assert
		assert.NoError(t, err)
	})

	t.Run("DeletePrefix removes one folder only", func(t *testing.T) {
		// Arrange
		for _, key := range []string{"prefix/1/a.json", "prefix/1/deep/b.json", "prefix/10/c.json"} {
			require.NoError(t, store.Put(ctx, key, []byte("data")))
		}

		// Act
		require.NoError(t, store.DeletePrefix(ctx, "prefix/1/"))
		require.NoError(t, store.DeletePrefix(ctx, "prefix/1/"), "it is idempotent")

		// Assert
		for key, want := range map[string]bool{"prefix/1/a.json": false, "prefix/1/deep/b.json": false, "prefix/10/c.json": true} {
			exists, err := store.Exists(ctx, key)
			require.NoError(t, err)
			assert.Equal(t, want, exists, key)
		}
	})

	t.Run("DeletePrefix refuses a prefix that is not one folder", func(t *testing.T) {
		for _, prefix := range []string{"", "/", "./", "../", "../x/", "a/../", "a//", "/a/", "prefix/1"} {
			assert.ErrorIs(t, store.DeletePrefix(ctx, prefix), objectstore.ErrInvalidPrefix, prefix)
		}
	})

	t.Run("Folders lists one level", func(t *testing.T) {
		// Arrange
		lister, ok := store.(objectstore.FolderLister)
		require.True(t, ok)
		for _, key := range []string{"list/1/a.json", "list/1/deep/b.json", "list/2/c.json", "list/file.json", "listing/3/d.json"} {
			require.NoError(t, store.Put(ctx, key, []byte("data")))
		}

		// Act
		var folders []string
		for folder, err := range lister.Folders(ctx, "list/") {
			require.NoError(t, err)
			folders = append(folders, folder)
		}

		// Assert
		assert.ElementsMatch(t, []string{"1", "2"}, folders)
		for range lister.Folders(ctx, "list/") {
			break // a caller may stop early
		}
		for range lister.Folders(ctx, "nothing-here/") {
			t.Error("a missing folder is empty")
		}
		for _, err := range lister.Folders(ctx, "/") {
			require.ErrorIs(t, err, objectstore.ErrInvalidPrefix)
		}
	})

	t.Run("LastModified is the time of the newest object", func(t *testing.T) {
		// Arrange
		lister, ok := store.(objectstore.FolderLister)
		require.True(t, ok)
		require.NoError(t, store.Put(ctx, "age/1/deep/a.json", []byte("data")))

		// Act
		modified, err := lister.LastModified(ctx, "age/1/")

		// Assert
		require.NoError(t, err)
		assert.WithinDuration(t, time.Now(), modified, time.Minute)
		_, err = lister.LastModified(ctx, "age/2/")
		require.ErrorIs(t, err, objectstore.ErrObjectNotFound)
		_, err = lister.LastModified(ctx, "")
		require.ErrorIs(t, err, objectstore.ErrInvalidPrefix)
	})

	t.Run("Exists returns true for existing key", func(t *testing.T) {
		// Arrange
		key := "test/exists-true.json"
		require.NoError(t, store.Put(ctx, key, []byte("data")))

		// Act
		exists, err := store.Exists(ctx, key)

		// Assert
		require.NoError(t, err)
		assert.True(t, exists)
	})

	t.Run("Exists returns false for missing key", func(t *testing.T) {
		// Act
		exists, err := store.Exists(ctx, "nonexistent/exists-false.json")

		// Assert
		require.NoError(t, err)
		assert.False(t, exists)
	})

	t.Run("Put and Get with nested keys", func(t *testing.T) {
		// Arrange
		key := "workflows/abc-123/journal/42/input.json"
		data := []byte(`{"param":"value"}`)

		// Act
		require.NoError(t, store.Put(ctx, key, data))
		got, err := store.Get(ctx, key)

		// Assert
		require.NoError(t, err)
		assert.Equal(t, data, got)
	})

	t.Run("Put and Get empty data", func(t *testing.T) {
		// Arrange
		key := "test/empty.json"

		// Act
		require.NoError(t, store.Put(ctx, key, []byte{}))
		got, err := store.Get(ctx, key)

		// Assert
		require.NoError(t, err)
		assert.Equal(t, []byte{}, got)
	})

	t.Run("Get returns copy not reference", func(t *testing.T) {
		// Arrange
		key := "test/copy.json"
		require.NoError(t, store.Put(ctx, key, []byte("original")))

		// Act
		got1, _ := store.Get(ctx, key)
		got1[0] = 'X' // mutate first copy
		got2, _ := store.Get(ctx, key)

		// Assert - second get should return the original data
		assert.Equal(t, []byte("original"), got2)
	})
}

func testStreamer(t *testing.T, store objectstore.ObjectStore) {
	t.Helper()
	ctx := context.Background()
	streamer, ok := store.(objectstore.Streamer)
	require.True(t, ok)
	// Over two parts of an S3 upload
	data := bytes.Repeat([]byte("0123456789abcdef"), 33<<20/16)
	require.NoError(t, streamer.PutStream(ctx, "stream/a", bytes.NewReader(data)))

	for _, offset := range []int64{0, 5, 20 << 20, int64(len(data)), int64(len(data)) + 1} {
		body, err := streamer.Open(ctx, "stream/a", offset)
		require.NoError(t, err, "offset %d", offset)
		got, err := io.ReadAll(body)
		require.NoError(t, err, "offset %d", offset)
		require.NoError(t, body.Close())
		assert.True(t, bytes.Equal(data[min(offset, int64(len(data))):], got), "offset %d", offset)
	}

	_, err := streamer.Open(ctx, "stream/missing", 0)
	require.ErrorIs(t, err, objectstore.ErrObjectNotFound)

	for name, failure := range map[string]error{"error": errors.New("broken"), "cut short": io.ErrUnexpectedEOF} {
		for _, size := range []int{10, 20 << 20} {
			broken := io.MultiReader(bytes.NewReader(data[:size]), iotest.ErrReader(failure))
			require.Error(t, streamer.PutStream(ctx, "stream/a", broken), "%s after %d bytes", name, size)
			got, err := store.Get(ctx, "stream/a")
			require.NoError(t, err)
			assert.Len(t, got, len(data), "%s after %d bytes: the old object stays", name, size)
		}
	}
}
