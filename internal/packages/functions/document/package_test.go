package document_test

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/document"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func run(t *testing.T, store *files.Store, fn string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, f := range document.New(store).Functions {
		if f.ID == fn {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

func newStore() *files.Store { return files.New(objectstore.NewMemoryObjectStore()) }

func TestMake_FromTemplateToStore(t *testing.T) {
	store := newStore()
	_, err := store.Put(context.Background(), "templates/a.md", []byte("# Hi {{.name}}"))
	require.NoError(t, err)
	for fn, magic := range map[string]string{
		document.ToPDFFunctionID: "%PDF-", document.ToDOCXFunctionID: "PK", document.ToPPTXFunctionID: "PK",
	} {
		out := run(t, store, fn, map[string]any{"template": "templates/a.md", "data": map[string]any{"name": "Ana"}, "output": "out/" + fn})

		require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
		assert.Equal(t, "out/"+fn, out.Data["file"])
		data, err := store.Get(context.Background(), "out/"+fn)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(string(data), magic))
		assert.Equal(t, len(data), out.Data["size"])
	}
}

func TestMake_Inline(t *testing.T) {
	out := run(t, nil, document.ToPDFFunctionID, map[string]any{"markdown": "{ not a template }"})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	data, err := base64.StdEncoding.DecodeString(out.Data["contentBase64"].(string))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(data), "%PDF-"))
}

func TestMake_Errors(t *testing.T) {
	for want, data := range map[string]map[string]any{
		"markdown or template": {},
		"data must be":         {"markdown": "a", "data": []any{1}},
		"pageSize":             {"markdown": "a", "pageSize": "a9"},
		"picture ../x.png":     {"markdown": "![a](../x.png)"},
		"no entry for key":     {"markdown": "{{.client}}"}, // data did not arrive
		"nope":                 {"markdown": "{{.nope}}", "data": map[string]any{"a": 1}},
	} {
		out := run(t, newStore(), document.ToPDFFunctionID, data)

		assert.Equal(t, workflow.FunctionError, out.Status, want)
		assert.Contains(t, out.Data["error"], want)
	}
}
