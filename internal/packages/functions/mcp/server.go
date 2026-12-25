package mcp

import (
	"context"
	"errors"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Server is an MCP server the engine connects to on behalf of an ai/agent node (issue #157).
// URL and Token come from a credential the schema names, never from the model.
type Server struct {
	URL     string
	Token   string
	Timeout time.Duration
}

// ServerTool is one tool a server offers.
type ServerTool struct {
	Name        string
	Description string
	InputSchema map[string]any
	// Repeatable is true when the server marks the tool as read only or idempotent.
	Repeatable bool
}

func (s Server) connection() (connection, error) {
	c := connection{url: strings.TrimSpace(s.URL), token: s.Token, timeout: s.Timeout}
	if c.url == "" {
		return c, ErrURLRequired
	}
	if c.timeout <= 0 {
		c.timeout = defaultTimeoutSeconds * time.Second
	}
	return c, nil
}

// ListServerTools lists every tool the server offers, following pagination, with the same client,
// timeout and response size limit as mcp/list-tools.
func ListServerTools(ctx context.Context, s Server) ([]ServerTool, error) {
	conn, err := s.connection()
	if err != nil {
		return nil, err
	}
	tools := make([]ServerTool, 0)
	err = withSessionCtx(ctx, conn, func(ctx context.Context, cs *sdk.ClientSession) error {
		for tool, iterErr := range cs.Tools(ctx, nil) {
			if iterErr != nil {
				return iterErr
			}
			schema, plainErr := toPlain(tool.InputSchema)
			if plainErr != nil {
				return plainErr
			}
			m, _ := schema.(map[string]any)
			tools = append(tools, ServerTool{
				Name: tool.Name, Description: tool.Description, InputSchema: m,
				Repeatable: tool.Annotations != nil && (tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint),
			})
		}
		return nil
	})
	return tools, err
}

// ErrToolFailed is returned by CallServerTool when the tool reported an error (isError).
var ErrToolFailed = errors.New("MCP tool reported an error")

// CallServerTool calls one tool with the same client, timeout and size limits as mcp/call and
// returns the same output (text, content, structured, isError, truncated). When the tool reports
// an error the output is returned too, with an error wrapping ErrToolFailed.
func CallServerTool(ctx context.Context, s Server, tool string, args map[string]any) (map[string]any, error) {
	conn, err := s.connection()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(tool) == "" {
		return nil, ErrToolRequired
	}
	var result *sdk.CallToolResult
	err = withSessionCtx(ctx, conn, func(ctx context.Context, cs *sdk.ClientSession) error {
		var callErr error
		result, callErr = cs.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
		return callErr
	})
	if err != nil {
		return nil, err
	}
	output, err := callOutput(result)
	if err != nil {
		return nil, err
	}
	if result.IsError {
		return output, ErrToolFailed
	}
	return output, nil
}
