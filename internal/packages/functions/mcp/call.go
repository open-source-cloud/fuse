package mcp

import (
	"context"
	"errors"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// CallFunctionID is the id of the call function
const CallFunctionID = "call"

// ErrToolRequired is returned when the tool input is missing
var ErrToolRequired = errors.New("tool is required")

// CallFunctionMetadata returns the metadata for mcp/call
func CallFunctionMetadata() workflow.FunctionMetadata {
	params := connectionParameters()
	params = append(params,
		workflow.ParameterSchema{
			Name:        "tool",
			Type:        "string",
			Required:    true,
			Description: "Name of the tool to call, as returned by mcp/list-tools",
		},
		workflow.ParameterSchema{
			Name:        "arguments",
			Type:        "map",
			Required:    false,
			Description: "Tool arguments as a JSON object, matching the tool's input schema",
		},
	)
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "text", Type: "string", Description: "Text content of the result, joined by new lines"},
				{Name: "content", Type: "[]any", Description: "Content items of the result (text, image, resource, ...)"},
				{Name: "structured", Type: "any", Description: "Structured content of the result, when the tool returns one"},
				{Name: "isError", Type: "bool", Description: "True when the tool reported an error"},
			},
			Edges: []workflow.OutputEdgeMetadata{},
		},
	}
}

// CallFunction calls one tool on an MCP server. A tool that reports an error (isError) fails the
// node with the same output, so error edges and retries apply.
func CallFunction(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	conn, err := connectionFrom(input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	tool := strings.TrimSpace(input.GetStr("tool"))
	if tool == "" {
		return workflow.NewFunctionResultError(ErrToolRequired)
	}
	args, _ := input.Get("arguments").(map[string]any)

	var result *sdk.CallToolResult
	err = withSession(conn, func(ctx context.Context, cs *sdk.ClientSession) error {
		var callErr error
		result, callErr = cs.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
		return callErr
	})
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}

	output, err := callOutput(result)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if result.IsError {
		output["error"] = output["text"]
		return workflow.NewFunctionResult(workflow.FunctionError, output), nil
	}
	return workflow.NewFunctionResultSuccessWith(output), nil
}

func callOutput(result *sdk.CallToolResult) (map[string]any, error) {
	content, err := toPlain(result.Content)
	if err != nil {
		return nil, err
	}
	var structured any
	if result.StructuredContent != nil {
		if structured, err = toPlain(result.StructuredContent); err != nil {
			return nil, err
		}
	}
	texts := make([]string, 0, len(result.Content))
	for _, c := range result.Content {
		if t, ok := c.(*sdk.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	return map[string]any{
		"text":       strings.Join(texts, "\n"),
		"content":    content,
		"structured": structured,
		"isError":    result.IsError,
	}, nil
}
