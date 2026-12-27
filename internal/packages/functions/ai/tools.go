package ai

import (
	"sort"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ToolRegistry is the minimal slice of the package registry that the ai/agent
// node needs to turn existing FUSE functions into LLM tools and to invoke them.
//
// It is declared here (in package ai) and implemented by an adapter in package
// packages on purpose: package packages already imports ai (to register the ai
// package), so ai must NOT import internal/packages or it would create an import
// cycle. Depending on this interface — which ai owns — keeps the dependency
// pointing the right way (packages -> ai).
type ToolRegistry interface {
	// ListTools returns the functions eligible to be exposed to the model as
	// tools: synchronous functions with declared parameters, and the slow ones an
	// agent may use without bound inputs (ADR-0071).
	ListTools() []ToolDescriptor
	// InvokeTool runs the function identified by its full id (e.g.
	// "fuse/pkg/logic/sum") synchronously in-process and returns its result inline
	// (FunctionResult.Async == false). No worker handle is involved: Phase B exposes
	// only synchronous tools, so the actor system is never reached.
	InvokeTool(functionID string, execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error)
	// BoundTool returns the descriptor of a function the node offers with some inputs bound to
	// values the schema author wrote (issue #159), with those inputs removed from the schema the
	// model sees. It fails when the function cannot be a tool even with those bindings, for
	// example when an input that carries a credential is left for the model to fill.
	BoundTool(functionID string, bound []string) (ToolDescriptor, error)
	// WorkflowSteps returns the functions that a workflow written by an agent may use although its node
	// does not offer them as tools: the ones that choose, repeat, wait or compute, and have no effect
	// outside (ADR-0112).
	WorkflowSteps() []ToolDescriptor
	// AccountTools returns the functions of a package, or of a group of packages, that a node offers with the
	// inputs of an account bound (ADR-0116).
	AccountTools(group string, bound []string) ([]AccountTool, error)
}

// Effect says whether a call changes something outside the engine.
type Effect int

const (
	// EffectNone is a call that reads, computes or saves a file of the engine.
	EffectNone Effect = iota
	// EffectActs is a call that sends, writes, deletes or spends, or one nobody knows better about.
	EffectActs
	// EffectByMethod is an HTTP request, which only reads when its method is GET or HEAD.
	EffectByMethod
)

// AccountTool is a function that an account of the node gives the agent.
type AccountTool struct {
	ToolDescriptor
	// Name is the function inside the group, such as send or emails/send.
	Name string
	// Binds are the inputs of the function that the account fills in.
	Binds []string
	// SavesTo is the input that names the file the function saves, or empty.
	SavesTo string
}

// ToolDescriptor describes one function exposed to the model as a tool.
type ToolDescriptor struct {
	// FunctionID is the real, full function id, e.g. "fuse/pkg/logic/sum".
	FunctionID string
	// MangledName is the provider-safe tool name, e.g. "fuse__pkg__logic__sum".
	MangledName string
	// Description is shown to the model.
	Description string
	// Parameters is a JSON Schema object describing the tool's arguments.
	Parameters map[string]any
	// OptIn tools are offered only when allowedTools names them. Imported packages can add
	// hundreds of functions, and providers cap the number of tools (OpenAI: 128).
	OptIn bool
	// Repeatable tools may run again when a restart cut them off (ADR-0070).
	Repeatable bool
	// Slow tools are run by the engine while the agent is stopped (ADR-0071).
	Slow bool
	// Restartable slow tools may be started again with the same execution id after a restart.
	Restartable bool
	// Outputs are the JSON Schemas of what the function returns, by name.
	Outputs map[string]any
	// Branches are the conditions of the edges a function chooses between.
	Branches []WorkflowBranch
	// OpenInputs is true for a function that also takes inputs it does not declare.
	OpenInputs bool
	// Effect is what an agent with confirm asks a person about (ADR-0116).
	Effect Effect
}

// WorkflowBranch is a condition an edge can have after a function that chooses.
type WorkflowBranch struct {
	Name  string
	Value any
}

// toolNameSeparator replaces "/" in tool names because most providers restrict
// tool names to [A-Za-z0-9_-].
const toolNameSeparator = "__"

// JSON Schema primitive type names reused by the converter below.
const (
	jsonTypeObject = "object"
	jsonTypeMap    = "map"
	jsonTypeArray  = "array"
)

// MangleToolName converts a function id into a provider-safe tool name by
// replacing "/" with "__".
func MangleToolName(functionID string) string {
	return strings.ReplaceAll(functionID, "/", toolNameSeparator)
}

// DemangleToolName is the inverse of MangleToolName.
func DemangleToolName(toolName string) string {
	return strings.ReplaceAll(toolName, toolNameSeparator, "/")
}

// ParameterSchemaToJSONSchema converts a function's declared input parameters
// into a JSON Schema "object" suitable for a tool declaration. Parameters with
// no declared fields produce an empty-properties object so zero-arg tools remain
// callable. The "required" list is sorted for deterministic output.
func ParameterSchemaToJSONSchema(params []workflow.ParameterSchema) map[string]any {
	properties := make(map[string]any, len(params))
	required := make([]string, 0, len(params))

	for _, p := range params {
		prop := map[string]any{"type": jsonSchemaType(p.Type)}
		if p.Description != "" {
			prop["description"] = p.Description
		}
		if p.Default != nil {
			prop["default"] = p.Default
		}
		properties[p.Name] = prop
		if p.Required {
			required = append(required, p.Name)
		}
	}

	schema := map[string]any{
		"type":       jsonTypeObject,
		"properties": properties,
	}
	if len(required) > 0 {
		sort.Strings(required)
		schema["required"] = required
	}
	return schema
}

// jsonSchemaType maps FUSE parameter type strings (which mirror Go types) onto
// JSON Schema primitive types. Slice types (prefixed "[]") and the generic
// "array"/"slice" map to "array"; unknown types fall back to "string".
func jsonSchemaType(t string) string {
	if strings.HasPrefix(t, "[]") {
		return jsonTypeArray
	}
	switch t {
	case "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "integer":
		return "integer"
	case "float", "float32", "float64", "number":
		return "number"
	case "bool", "boolean":
		return "boolean"
	case "map", jsonTypeObject:
		return jsonTypeObject
	case jsonTypeArray, "slice":
		return jsonTypeArray
	default:
		return "string"
	}
}
