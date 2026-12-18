// Package ai provides LLM-backed workflow nodes, including chat, agents, and
// structured classification functions.
package ai

import (
	"github.com/open-source-cloud/fuse/pkg/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the ai function package.
const PackageID = "fuse/pkg/ai"

// New creates a new ai Package. The LLM provider registry is closed over by the
// function implementations so they can resolve providers at execution time; the
// tool registry lets the agent expose existing functions as tools and invoke them;
// the usage recorder surfaces token usage to observability (ADR-0029).
func New(providers llm.Registry, tools ToolRegistry, usage UsageRecorder) *workflow.Package {
	if usage == nil {
		usage = NopUsageRecorder{}
	}
	return workflow.NewPackage(
		PackageID,
		workflow.NewFunction(ChatFunctionID, ChatFunctionMetadata(), makeChatFunction(providers, usage)),
		workflow.NewFunction(AgentFunctionID, AgentFunctionMetadata(), makeAgentFunction(providers, tools, usage)),
		workflow.NewFunction(ExtractFunctionID, ExtractFunctionMetadata(), makeExtractFunction(providers, usage)),
		workflow.NewFunction(TransformFunctionID, TransformFunctionMetadata(), makeTransformFunction(providers, usage)),
		workflow.NewFunction(ClassifyFunctionID, ClassifyFunctionMetadata(), makeClassifyFunction(providers, usage)),
	)
}
