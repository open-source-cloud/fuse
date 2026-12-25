package archive_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/archive"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func write(t *testing.T, store *files.Store, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	return run(t, store, archive.ZipWriteFunctionID, data)
}

func unzip(t *testing.T, data []byte) []entry {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	out := make([]entry, 0, len(r.File))
	for _, f := range r.File {
		rc, err := f.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(rc)
		require.NoError(t, err)
		out = append(out, entry{f.Name, string(content)})
	}
	return out
}

func storeWith(t *testing.T, entries ...entry) *files.Store {
	t.Helper()
	store := files.New(objectstore.NewMemoryObjectStore())
	for _, e := range entries {
		_, err := store.Put(context.Background(), e.name, []byte(e.content))
		require.NoError(t, err)
	}
	return store
}

func TestZipWrite_WritesStoredFilesTextAndBase64(t *testing.T) {
	store := storeWith(t, entry{"in/1.pdf", "%PDF\xff"}, entry{"in/2.xml", "<a/>"})

	out := write(t, store, map[string]any{"output": "out/all.zip", "entries": []any{
		"in/1.pdf",
		map[string]any{"name": "xml/2.xml", "file": "in/2.xml"},
		map[string]any{"name": "ação.txt", "text": "olá"},
		map[string]any{"name": "photo.jpg", "contentBase64": base64.StdEncoding.EncodeToString([]byte("\xff\xd8"))},
		map[string]any{"name": "empty.txt", "text": ""},
	}})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	data, err := store.Get(context.Background(), "out/all.zip")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"file": "out/all.zip", "size": len(data), "count": 5}, out.Data)
	assert.Equal(t, []entry{
		{"1.pdf", "%PDF\xff"}, {"xml/2.xml", "<a/>"}, {"ação.txt", "olá"}, {"photo.jpg", "\xff\xd8"}, {"empty.txt", ""},
	}, unzip(t, data))
}

func TestZipWrite_TakesTheEntriesOfZipRead(t *testing.T) {
	want := []entry{{"acts/1.xml", "<a>ação</a>"}, {"2.xml", "<b/>"}}
	entries := read(t, nil, map[string]any{"contentBase64": base64.StdEncoding.EncodeToString(zipOf(t, want...))}).Data["entries"]

	out := write(t, nil, map[string]any{"entries": entries})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	data, err := base64.StdEncoding.DecodeString(out.Data["contentBase64"].(string))
	require.NoError(t, err)
	assert.Equal(t, want, unzip(t, data))
}

func TestZipWrite_TakesAListOfKeys(t *testing.T) {
	store := storeWith(t, entry{"p/1.png", "1"}, entry{"p/2.png", "2"})

	out := write(t, store, map[string]any{"entries": []string{"p/1.png", "p/2.png"}})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assert.Equal(t, 2, out.Data["count"])
}

func TestZipWrite_Errors(t *testing.T) {
	text := func(name string) map[string]any { return map[string]any{"name": name, "text": "x"} }
	noise := make([]byte, 2<<20)
	random := rand.New(rand.NewPCG(1, 2))
	for i := range noise {
		noise[i] = byte(random.UintN(256))
	}
	store := storeWith(t, entry{"a/1.xml", "a"}, entry{"b/1.xml", "b"}, entry{"noise", string(noise)}).WithMaxSize(3 << 20)
	tests := map[string]struct {
		entries any
		output  string
		want    string
	}{
		"no entries":            {entries: nil, want: "at least one file"},
		"empty list":            {entries: []any{}, want: "at least one file"},
		"too many":              {entries: make([]any, 50_001), want: "more than 50000 files"},
		"not a file":            {entries: []any{text("a"), 7}, want: "entries[1]: must be a file key"},
		"no content":            {entries: []any{map[string]any{"name": "a"}}, want: "with one of"},
		"two contents":          {entries: []any{map[string]any{"name": "a", "text": "x", "file": "a/1.xml"}}, want: "with one of"},
		"text is not a string":  {entries: []any{map[string]any{"name": "a", "text": 7}}, want: "with one of"},
		"text without a name":   {entries: []any{map[string]any{"text": "x"}}, want: "name must be"},
		"climbs out":            {entries: []any{text("../a")}, want: "name must be"},
		"absolute":              {entries: []any{text("/etc/passwd")}, want: "name must be"},
		"windows path":          {entries: []any{text(`..\a`)}, want: "name must be"},
		"same name":             {entries: []any{"a/1.xml", "b/1.xml"}, want: "entries[1]: 1.xml: two files"},
		"same name, other form": {entries: []any{text("a/b"), text("./a//b")}, want: "two files"},
		"missing file":          {entries: []any{"a/9.xml"}, want: "file not found"},
		"key climbs out":        {entries: []any{map[string]any{"name": "a", "file": "../workflows/x"}}, want: "invalid file key"},
		"bad base64":            {entries: []any{map[string]any{"name": "a", "contentBase64": "%"}}, want: "decode contentBase64"},
		"too large":             {entries: []any{"noise", map[string]any{"name": "b", "file": "noise"}}, output: "o.zip", want: "add up to more"},
		"too large inline":      {entries: []any{"noise"}, want: "set output"},
		"bad output":            {entries: []any{text("a")}, output: "../o.zip", want: "invalid file key"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			out := write(t, store, map[string]any{"entries": tt.entries, "output": tt.output})

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, fmt.Sprint(out.Data), tt.want)
		})
	}
}
