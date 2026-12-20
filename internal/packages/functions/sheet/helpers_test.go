package sheet_test

import (
	"context"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/sheet"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

// run executes one sheet function with the given input against store.
func run(t *testing.T, store *files.Store, fn string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	pkg := sheet.New(store)
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, f := range pkg.Functions {
		if f.ID == fn {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

func newStore() *files.Store {
	return files.New(objectstore.NewMemoryObjectStore())
}

// putFile saves content under files/<key> in store.
func putFile(t *testing.T, store *files.Store, key, content string) {
	t.Helper()
	_, err := store.Put(context.Background(), key, []byte(content))
	require.NoError(t, err)
}
