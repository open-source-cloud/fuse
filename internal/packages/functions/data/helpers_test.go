package data_test

import (
	"encoding/json"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	obj  = map[string]any
	list = []any
)

// runInput executes one data function.
func runInput(t *testing.T, fn string, input obj) workflow.FunctionOutput {
	t.Helper()
	return runPackage(t, data.New(nil, nil), fn, input)
}

func runPackage(t *testing.T, pkg *workflow.Package, fn string, input obj) workflow.FunctionOutput {
	t.Helper()
	in, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)
	for _, f := range pkg.Functions {
		if f.ID == fn {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: in})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

// runJSON executes one data function with JSON input, which is how data arrives from the API,
// and requires success.
func runJSON(t *testing.T, fn, input string) obj {
	t.Helper()
	var in obj
	require.NoError(t, json.Unmarshal([]byte(input), &in))
	out := runInput(t, fn, in)
	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	return out.Data
}

// failJSON executes one data function and returns the error text it must fail with.
func failJSON(t *testing.T, fn, input string) string {
	t.Helper()
	var in obj
	require.NoError(t, json.Unmarshal([]byte(input), &in))
	return failInput(t, fn, in)
}

func failInput(t *testing.T, fn string, input obj) string {
	t.Helper()
	out := runInput(t, fn, input)
	require.Equal(t, workflow.FunctionError, out.Status, "%v", out.Data)
	text, ok := out.Data["error"].(string)
	require.True(t, ok, "%v", out.Data)
	return text
}

func assertJSON(t *testing.T, want string, got any) {
	t.Helper()
	b, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, want, string(b))
}
