package mcpserver

import (
	"context"
	"net/http"
	"net/url"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/dtos"
)

type (
	disableSchemaInput struct {
		SchemaID string `json:"schemaId" jsonschema:"the workflow schema id"`
		Reason   string `json:"reason,omitempty" jsonschema:"why the workflow is turned off"`
	}
	deleteSchemaInput struct {
		SchemaID string `json:"schemaId" jsonschema:"the workflow schema id"`
		Force    bool   `json:"force,omitempty" jsonschema:"delete it even if other workflows start it; their step fails from then on"`
	}
)

// registerSchemaSwitch adds the tools that turn workflows off and on, and delete them.
func (t *tools) registerSchemaSwitch(s *mcp.Server) {
	change := &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)}

	mcp.AddTool(s, &mcp.Tool{
		Name: "disable_schema",
		Description: "Turn a workflow off, so nothing starts it until enable_schema: no request, schedule, webhook, event, " +
			"queue, e-mail, chat or other workflow. Runs in progress go on: stop them with cancel_workflow.",
		Annotations: change,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in disableSchemaInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/schemas/"+url.PathEscape(in.SchemaID)+"/disable", dtos.DisableSchemaRequest{Reason: in.Reason})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "enable_schema",
		Description: "Turn a workflow on again. Its schedule goes on from now, without the times that passed.",
		Annotations: change,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in schemaRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, "/v1/schemas/"+url.PathEscape(in.SchemaID)+"/enable", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "delete_schema",
		Description: "Delete a workflow. Runs in progress go on, and past runs keep their history. It is refused when other " +
			"workflows start it, unless force is set. To stop it for a while, use disable_schema.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in deleteSchemaInput) (*mcp.CallToolResult, any, error) {
		path := "/v1/schemas/" + url.PathEscape(in.SchemaID)
		if in.Force {
			path += "?force=true"
		}
		return t.call(ctx, req, http.MethodDelete, path, nil)
	})
}
