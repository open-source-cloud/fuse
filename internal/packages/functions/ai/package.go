// Package ai provides LLM-backed workflow nodes, including chat, agents, and
// functions that extract, transform, classify and decide.
package ai

import (
	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the ai function package.
const PackageID = "fuse/pkg/ai"

// Options are engine services some ai functions use. A nil field turns its feature off.
type Options struct {
	// Refs resolves credential references in agent tool config (ADR-0031).
	Refs RefResolver
	// MCP lets agents use the tools of the MCP servers their node names (issue #157).
	MCP MCPClient
	// Agents keeps agent runs so they survive a restart (ADR-0070). Without it they are kept in
	// memory.
	Agents agents.Store
	// Live shows the answers of conversations while they are written (ADR-0072).
	Live *agents.Live
	// Workflows keeps the workflows that agents write (ADR-0112).
	Workflows WorkflowStore
	// Files has the images that ai/extract reads.
	Files *files.Store
}

// New creates a new ai Package. The LLM provider registry is closed over by the
// function implementations so they can resolve providers at execution time; the
// tool registry lets the agent expose existing functions as tools and invoke them;
// the usage recorder surfaces token usage to observability (ADR-0029).
func New(providers llm.Registry, tools ToolRegistry, usage UsageRecorder, opts Options) *workflow.Package {
	if usage == nil {
		usage = NopUsageRecorder{}
	}
	if opts.Agents == nil {
		opts.Agents = agents.NewMemoryStore()
	}
	return workflow.NewPackage(
		PackageID,
		workflow.NewFunction(ChatFunctionID, ChatFunctionMetadata(), makeChatFunction(providers, usage)),
		workflow.NewFunction(AgentFunctionID, AgentFunctionMetadata(), makeAgentFunction(providers, tools, usage, opts)),
		workflow.NewFunction(ExtractFunctionID, ExtractFunctionMetadata(), makeExtractFunction(providers, usage, opts.Files)),
		workflow.NewFunction(TransformFunctionID, TransformFunctionMetadata(), makeTransformFunction(providers, usage)),
		workflow.NewFunction(ClassifyFunctionID, ClassifyFunctionMetadata(), makeClassifyFunction(providers, usage)),
		workflow.NewFunction(DecideFunctionID, DecideFunctionMetadata(), makeDecideFunction(providers, usage)),
	).Resumable()
}
