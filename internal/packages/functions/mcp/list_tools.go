package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ListToolsFunctionID is the id of the list-tools function
const ListToolsFunctionID = "list-tools"

// ListToolsFunctionMetadata returns the metadata for mcp/list-tools
func ListToolsFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: connectionParameters(),
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "tools", Type: "[]map", Description: "Tools offered by the server: name, title, description, inputSchema"},
				{Name: "count", Type: "int", Description: "Number of tools"},
			},
			Edges: []workflow.OutputEdgeMetadata{},
		},
	}
}

// ListToolsFunction lists every tool an MCP server offers, following pagination.
func ListToolsFunction(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	conn, err := connectionFrom(execInfo.Input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}

	tools := make([]any, 0)
	err = withSession(conn, func(ctx context.Context, cs *sdk.ClientSession) error {
		for tool, iterErr := range cs.Tools(ctx, nil) {
			if iterErr != nil {
				return iterErr
			}
			plain, plainErr := toPlain(map[string]any{
				"name":        tool.Name,
				"title":       tool.Title,
				"description": tool.Description,
				"inputSchema": tool.InputSchema,
			})
			if plainErr != nil {
				return plainErr
			}
			tools = append(tools, plain)
		}
		return nil
	})
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"tools": tools, "count": len(tools)}), nil
}
