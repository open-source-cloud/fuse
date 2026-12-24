package mcp_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/mcp"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListToolsFunction_ListsServerTools(t *testing.T) {
	// Arrange
	srv := newTestServer(t, testToken)
	info := execInfo(t, map[string]any{"url": srv.URL, "token": testToken})

	// Act
	result, err := mcp.ListToolsFunction(info)

	// Assert
	require.NoError(t, err)
	require.Equal(t, workflow.FunctionSuccess, result.Output.Status, result.Output.Data)
	assert.Equal(t, 3, result.Output.Data["count"])
	tools := result.Output.Data["tools"].([]any)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		m := tool.(map[string]any)
		names = append(names, m["name"].(string))
		assert.NotNil(t, m["inputSchema"])
	}
	assert.ElementsMatch(t, []string{"add", "big", "fail"}, names)
}

func TestPackage_RegistersFunctions(t *testing.T) {
	pkg := mcp.New()

	require.NoError(t, pkg.Validate())
	assert.Equal(t, mcp.PackageID, pkg.ID)
	assert.Len(t, pkg.Functions, 2)
}
