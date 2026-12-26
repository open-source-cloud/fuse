package system

import (
	"testing"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStartFunction_SucceedsWithoutOutput(t *testing.T) {
	result, err := StartFunction(&workflow.ExecutionInfo{})

	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	assert.Empty(t, result.Output.Data)
	assert.Empty(t, StartFunctionMetadata().Input.Parameters)
}
