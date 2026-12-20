package files_test

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCleanKey(t *testing.T) {
	tests := []struct {
		key     string
		want    string
		wantErr bool
	}{
		{key: "invoices/2026/12.xlsx", want: "invoices/2026/12.xlsx"},
		{key: "./a//b.csv", want: "a/b.csv"},
		{key: "", wantErr: true},
		{key: "/etc/passwd", wantErr: true},
		{key: "../workflows/x/journal.json", wantErr: true},
		{key: "a/../../b", wantErr: true},
		{key: `a\b`, wantErr: true},
		{key: ".", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			got, err := files.CleanKey(tt.key)
			if tt.wantErr {
				assert.ErrorIs(t, err, files.ErrInvalidKey)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestStore_PutGetUnderNamespace(t *testing.T) {
	objects := objectstore.NewMemoryObjectStore()
	store := files.New(objects)
	ctx := context.Background()

	key, err := store.Put(ctx, "./reports/a.csv", []byte("x"))
	require.NoError(t, err)
	assert.Equal(t, "reports/a.csv", key)

	raw, err := objects.Get(ctx, "files/reports/a.csv")
	require.NoError(t, err)
	assert.Equal(t, "x", string(raw))

	data, err := store.Get(ctx, "reports/a.csv")
	require.NoError(t, err)
	assert.Equal(t, "x", string(data))

	_, err = store.Get(ctx, "missing.csv")
	assert.ErrorIs(t, err, files.ErrNotFound)
}

func TestStore_WithoutObjectStore(t *testing.T) {
	_, err := files.New(nil).Get(context.Background(), "a.csv")
	assert.ErrorIs(t, err, files.ErrNoStore)
}

func TestStore_Load(t *testing.T) {
	store := files.New(objectstore.NewMemoryObjectStore())
	ctx := context.Background()
	_, err := store.Put(ctx, "k.bin", []byte("from-store"))
	require.NoError(t, err)
	src := files.Source{Key: "key", Text: "text", Base64: "b64"}

	tests := []struct {
		name    string
		inputs  map[string]string
		want    string
		wantErr error
	}{
		{name: "key wins", inputs: map[string]string{"key": "k.bin", "text": "inline"}, want: "from-store"},
		{name: "text", inputs: map[string]string{"text": "inline"}, want: "inline"},
		{name: "base64", inputs: map[string]string{"b64": base64.StdEncoding.EncodeToString([]byte("bin"))}, want: "bin"},
		{name: "none", inputs: map[string]string{}, wantErr: files.ErrNoSource},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := store.Load(ctx, func(k string) string { return tt.inputs[k] }, src)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(data))
		})
	}
}

func TestStore_RefusesFilesOverTheLimit(t *testing.T) {
	ctx := context.Background()
	store := files.New(objectstore.NewMemoryObjectStore()).WithMaxSize(10)
	_, err := store.Put(ctx, "big.csv", make([]byte, 11))
	require.NoError(t, err)
	_, err = store.Put(ctx, "ok.csv", make([]byte, 10))
	require.NoError(t, err)

	_, err = store.Get(ctx, "big.csv")
	require.ErrorIs(t, err, files.ErrTooLarge)
	_, err = store.Get(ctx, "ok.csv")
	require.NoError(t, err)

	get := func(name string) string {
		return map[string]string{"content": "12345678901", "b64": base64.StdEncoding.EncodeToString(make([]byte, 11))}[name]
	}
	_, err = store.Load(ctx, get, files.Source{Text: "content"})
	require.ErrorIs(t, err, files.ErrTooLarge)
	_, err = store.Load(ctx, get, files.Source{Base64: "b64"})
	require.ErrorIs(t, err, files.ErrTooLarge)
}
