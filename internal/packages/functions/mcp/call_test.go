package mcp_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/mcp"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type addInput struct {
	A int `json:"a"`
	B int `json:"b"`
}

type addOutput struct {
	Sum int `json:"sum"`
}

const testToken = "s3cret"

// newTestServer starts an MCP server with an "add" tool and a "fail" tool. When token is not
// empty it rejects requests without Authorization: Bearer <token>.
func newTestServer(t *testing.T, token string) *httptest.Server {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "test"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "add", Description: "Adds two numbers"},
		func(_ context.Context, _ *sdk.CallToolRequest, in addInput) (*sdk.CallToolResult, addOutput, error) {
			return nil, addOutput{Sum: in.A + in.B}, nil
		})
	sdk.AddTool(server, &sdk.Tool{Name: "big", Description: "Returns a large text"},
		func(_ context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
			text := strings.Repeat("a", 2<<20)
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}, nil, nil
		})
	sdk.AddTool(server, &sdk.Tool{Name: "fail", Description: "Always fails"},
		func(_ context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
			return nil, nil, errors.New("tool broke")
		})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func execInfo(t *testing.T, data map[string]any) *workflow.ExecutionInfo {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	return &workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "exec", Input: input}
}

func TestCallFunction_ReturnsStructuredResult(t *testing.T) {
	// Arrange
	srv := newTestServer(t, testToken)
	info := execInfo(t, map[string]any{
		"url":       srv.URL,
		"token":     secrets.NewSecretValue(testToken),
		"tool":      "add",
		"arguments": map[string]any{"a": 2, "b": 3},
	})

	// Act
	result, err := mcp.CallFunction(info)

	// Assert
	require.NoError(t, err)
	require.Equal(t, workflow.FunctionSuccess, result.Output.Status, result.Output.Data)
	assert.Equal(t, map[string]any{"sum": float64(5)}, result.Output.Data["structured"])
	assert.JSONEq(t, `{"sum":5}`, result.Output.Data["text"].(string))
	assert.Equal(t, false, result.Output.Data["isError"])
}

func TestCallFunction_ToolErrorFailsNode(t *testing.T) {
	srv := newTestServer(t, "")
	info := execInfo(t, map[string]any{"url": srv.URL, "tool": "fail"})

	result, err := mcp.CallFunction(info)

	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Equal(t, true, result.Output.Data["isError"])
	assert.Contains(t, result.Output.Data["error"], "tool broke")
}

func TestCallFunction_WrongTokenFails(t *testing.T) {
	srv := newTestServer(t, testToken)
	info := execInfo(t, map[string]any{"url": srv.URL, "token": "wrong", "tool": "add", "timeout": 5})

	result, err := mcp.CallFunction(info)

	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Contains(t, result.Output.Data["error"], "connect to MCP server")
}

func TestCallFunction_MissingInputs(t *testing.T) {
	tests := []struct {
		name string
		data map[string]any
		want string
	}{
		{name: "no url", data: map[string]any{"tool": "add"}, want: mcp.ErrURLRequired.Error()},
		{name: "no tool", data: map[string]any{"url": "http://localhost:1"}, want: mcp.ErrToolRequired.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := mcp.CallFunction(execInfo(t, tt.data))

			require.NoError(t, err)
			assert.Equal(t, workflow.FunctionError, result.Output.Status)
			assert.Equal(t, tt.want, result.Output.Data["error"])
		})
	}
}

func TestCallFunction_LargeResultIsTruncated(t *testing.T) {
	// Arrange
	srv := newTestServer(t, "")

	// Act
	result, err := mcp.CallFunction(execInfo(t, map[string]any{"url": srv.URL, "tool": "big"}))

	// Assert
	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionSuccess, result.Output.Status)
	data := result.Output.Data
	assert.Equal(t, true, data["truncated"])
	assert.LessOrEqual(t, len(data["text"].(string)), 1<<20)
	assert.Nil(t, data["content"])
}

func TestCallFunction_ResponseOverLimitFails(t *testing.T) {
	// Arrange
	srv := newTestServer(t, "")
	restore := mcp.SetResponseLimit(64 << 10)
	t.Cleanup(restore)

	// Act
	result, err := mcp.CallFunction(execInfo(t, map[string]any{"url": srv.URL, "tool": "big"}))

	// Assert
	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionError, result.Output.Status)
}

func TestListServerTools_ReturnsToolsWithSchemas(t *testing.T) {
	srv := newTestServer(t, testToken)

	tools, err := mcp.ListServerTools(context.Background(), mcp.Server{URL: srv.URL, Token: testToken})

	require.NoError(t, err)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
		if tool.Name == "add" {
			assert.Equal(t, "Adds two numbers", tool.Description)
			assert.Equal(t, "object", tool.InputSchema["type"])
		}
	}
	assert.ElementsMatch(t, []string{"add", "big", "fail"}, names)
}

func TestCallServerTool_ReturnsOutputAndToolErrors(t *testing.T) {
	srv := newTestServer(t, testToken)
	server := mcp.Server{URL: srv.URL, Token: testToken}

	out, err := mcp.CallServerTool(context.Background(), server, "add", map[string]any{"a": 2, "b": 3})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"sum": float64(5)}, out["structured"])

	out, err = mcp.CallServerTool(context.Background(), server, "fail", nil)
	require.ErrorIs(t, err, mcp.ErrToolFailed)
	assert.Equal(t, true, out["isError"])

	_, err = mcp.CallServerTool(context.Background(), mcp.Server{URL: srv.URL}, "add", nil)
	require.Error(t, err, "the server refuses a call without the token")
}

func TestCallFunction_ArgumentsAsText(t *testing.T) {
	srv := newTestServer(t, "")

	tests := []struct {
		name      string
		arguments any
		wantErr   bool
	}{
		{name: "object as JSON text", arguments: `{"a": 2, "b": 3}`},
		{name: "plain text", arguments: "a=2", wantErr: true},
		{name: "list", arguments: []any{2, 3}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := mcp.CallFunction(execInfo(t, map[string]any{"url": srv.URL, "tool": "add", "arguments": tt.arguments}))

			require.NoError(t, err)
			if tt.wantErr {
				assert.Equal(t, workflow.FunctionError, result.Output.Status)
				assert.Contains(t, result.Output.Data["error"], "not an object")
				return
			}
			assert.Equal(t, map[string]any{"sum": float64(5)}, result.Output.Data["structured"])
		})
	}
}
