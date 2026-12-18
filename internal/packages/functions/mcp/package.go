// Package mcp provides a client for MCP servers, so a workflow node or an agent can call a tool
// on any server that speaks the Model Context Protocol over Streamable HTTP.
package mcp

import "github.com/open-source-cloud/fuse/pkg/workflow"

// PackageID is the id of the mcp package
const PackageID = "fuse/pkg/mcp"

// New creates the mcp package
func New() *workflow.Package {
	return workflow.NewPackage(
		PackageID,
		workflow.NewFunction(CallFunctionID, CallFunctionMetadata(), CallFunction),
		workflow.NewFunction(ListToolsFunctionID, ListToolsFunctionMetadata(), ListToolsFunction),
	)
}
