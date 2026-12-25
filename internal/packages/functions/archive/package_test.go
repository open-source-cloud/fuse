package archive_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/archive"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type entry struct{ name, content string }

func zipOf(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		f, err := w.Create(e.name)
		require.NoError(t, err)
		_, err = f.Write([]byte(e.content))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func read(t *testing.T, store *files.Store, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	return run(t, store, archive.ZipReadFunctionID, data)
}

func run(t *testing.T, store *files.Store, id string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, fn := range archive.New(store).Functions {
		if fn.ID == id {
			result, err := fn.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	require.Fail(t, "no function "+id)
	return workflow.FunctionOutput{}
}

func TestZipRead_ReadsTheFilesThatMatch(t *testing.T) {
	store := files.New(objectstore.NewMemoryObjectStore())
	_, err := store.Put(context.Background(), "in/acts.zip", zipOf(t,
		entry{"acts/", ""}, entry{"acts/1.xml", "\ufeff<a>ação</a>"}, entry{"photo.jpg", "\xff\xd8"}, entry{"2.XML", "<b/>"}))
	require.NoError(t, err)

	out := read(t, store, map[string]any{"file": "in/acts.zip", "match": "*.xml"})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assert.Equal(t, map[string]any{"count": 2, "skipped": 1, "entries": []any{
		map[string]any{"name": "acts/1.xml", "size": 16, "text": "<a>ação</a>"},
		map[string]any{"name": "2.XML", "size": 4, "text": "<b/>"},
	}}, out.Data)
}

func TestZipRead_ConvertsTheEncoding(t *testing.T) {
	out := read(t, nil, map[string]any{
		"contentBase64": base64.StdEncoding.EncodeToString(zipOf(t, entry{"a.csv", "a\xe7\xe3o"})), "encoding": "latin1",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assert.Equal(t, "ação", out.Data["entries"].([]any)[0].(map[string]any)["text"])
}

func TestZipRead_Errors(t *testing.T) {
	encrypted := zipOf(t, entry{"a.xml", "<a/>"})
	encrypted[6] |= 1                                              // local header
	encrypted[bytes.Index(encrypted, []byte("PK\x01\x02"))+8] |= 1 // central directory
	tests := map[string]struct {
		zip   []byte
		input map[string]any
		want  string
	}{
		"a page saved as a zip": {zip: []byte("<html>sign in</html>"), want: "not a readable ZIP"},
		"binary file":           {zip: zipOf(t, entry{"a.jpg", "\xff\xd8"}), want: "a.jpg: not text"},
		"password":              {zip: encrypted, want: "password"},
		"zip bomb":              {zip: zipOf(t, entry{"a", strings.Repeat("x", 40<<20)}, entry{"b", strings.Repeat("x", 40<<20)}), want: "b: the files unzip to more"},
		"bad pattern":           {zip: zipOf(t), input: map[string]any{"match": "[a"}, want: "pattern"},
		"bad encoding":          {zip: zipOf(t), input: map[string]any{"encoding": "ebcdic"}, want: "encoding must be"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			input := map[string]any{"contentBase64": base64.StdEncoding.EncodeToString(tt.zip)}
			for k, v := range tt.input {
				input[k] = v
			}

			out := read(t, nil, input)

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, fmt.Sprint(out.Data), tt.want)
		})
	}
}
