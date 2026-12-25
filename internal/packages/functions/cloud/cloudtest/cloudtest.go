// Package cloudtest has test helpers shared by the aws, gcp and azure packages.
package cloudtest

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

// Run executes function fn of pkg with data as its input and returns the output
func Run(t *testing.T, pkg *workflow.Package, fn string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, f := range pkg.Functions {
		if f.ID == fn {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", StepKey: "step-key", Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

// NewStore returns a files store over a memory object store
func NewStore() *files.Store {
	return files.New(objectstore.NewMemoryObjectStore())
}
