package objectstore_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/require"
)

func TestFilesystemObjectStore(t *testing.T) {
	basePath := t.TempDir()
	store, err := objectstore.NewFilesystemObjectStore(basePath)
	require.NoError(t, err)

	testObjectStore(t, store)
}

func TestFilesystemObjectStore_KeyOutsideBasePath(t *testing.T) {
	parent := t.TempDir()
	outside := filepath.Join(parent, "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o600))
	store, err := objectstore.NewFilesystemObjectStore(filepath.Join(parent, "store"))
	require.NoError(t, err)
	require.NoError(t, os.Symlink(parent, filepath.Join(parent, "store", "link")))

	for _, key := range []string{"../outside.txt", "a/../../outside.txt", "link/outside.txt"} {
		t.Run(key, func(t *testing.T) {
			_, err := store.Get(t.Context(), key)
			require.Error(t, err)
			_, err = store.Size(t.Context(), key)
			require.Error(t, err)
			_, err = store.Exists(t.Context(), key)
			require.Error(t, err)
			require.Error(t, store.Put(t.Context(), key, []byte("changed")))
			require.Error(t, store.Delete(t.Context(), key))
		})
	}

	kept, err := os.ReadFile(outside) //nolint:gosec // G304: a path of this test
	require.NoError(t, err)
	require.Equal(t, "secret", string(kept))
}
