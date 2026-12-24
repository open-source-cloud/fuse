package ai

import (
	"context"
	"encoding/json"
	"fmt"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/toolutils"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// toolOutcome is what one tool call produced.
type toolOutcome struct {
	data map[string]any
	// err is the failure the model reads as the tool's result, so it can recover or report it.
	err string
}

// agentTool offers one Fuse function or MCP server tool to the model as an adk-go tool.
type agentTool struct {
	// name is what the model calls; id is what the step trace shows.
	name        string
	id          string
	description string
	parameters  map[string]any
	call        func(ctx context.Context, args map[string]any) toolOutcome
	trace       *agentTrace
}

// Name returns the name the model calls the tool by.
func (t *agentTool) Name() string { return t.name }

// Description returns what the model reads about the tool.
func (t *agentTool) Description() string { return t.description }

// IsLongRunning is false: every agent tool answers within the turn (ADR-0007).
func (t *agentTool) IsLongRunning() bool { return false }

// Declaration describes the tool to the model.
func (t *agentTool) Declaration() *genai.FunctionDeclaration {
	return &genai.FunctionDeclaration{Name: t.name, Description: t.description, ParametersJsonSchema: t.parameters}
}

// ProcessRequest adds the tool to a model request.
func (t *agentTool) ProcessRequest(_ agent.Context, req *model.LLMRequest) error {
	return toolutils.PackTool(req, t)
}

// Run invokes the tool and records the call. A failure is returned as the tool's result, never as an
// error, so the run goes on.
func (t *agentTool) Run(ctx agent.Context, input any) (map[string]any, error) {
	args, _ := input.(map[string]any)
	out := t.call(ctx, args)
	if out.err != "" {
		t.trace.addError(t.id, args, out.err)
		return map[string]any{"error": out.err}, nil
	}
	t.trace.add(map[string]any{"tool": t.id, "arguments": args, "result": out.data})
	return plainJSON(out.data), nil
}

// agentTrace is the list of steps the agent took.
type agentTrace struct {
	steps []map[string]any
}

func (t *agentTrace) add(step map[string]any) { t.steps = append(t.steps, step) }

func (t *agentTrace) addError(toolID string, args map[string]any, msg string) {
	step := map[string]any{"tool": toolID, "error": msg}
	if args != nil {
		step["arguments"] = args
	}
	t.add(step)
}

// onToolError answers a call adk-go could not run: a tool that was not offered, or one that panicked.
// The panic text may hold anything the tool was working with, so neither the model nor the trace
// gets it.
func (e *agentExecutor) onToolError(_ agent.Context, t tool.Tool, args map[string]any, _ error) (map[string]any, error) {
	id, msg := t.Name(), fmt.Sprintf("unknown or disallowed tool %q", t.Name())
	if known, ok := t.(*agentTool); ok {
		id, msg = known.id, "the tool failed with an internal error"
	}
	e.trace.addError(id, args, msg)
	return map[string]any{"error": msg}, nil
}

// functionCall returns the call of a Fuse function. Bound inputs (issue #159) are merged after the
// model wrote its arguments and never reach the step trace.
func (e *agentExecutor) functionCall(id string) func(context.Context, map[string]any) toolOutcome {
	return func(_ context.Context, args map[string]any) toolOutcome {
		callArgs := args
		bt, isBound := e.bound[id]
		if isBound {
			callArgs = bt.withBindings(args)
		}
		input, err := workflow.NewFunctionInputWith(callArgs)
		if err != nil {
			return toolOutcome{err: fmt.Sprintf("failed to build tool input: %v", err)}
		}
		result, err := e.tools.InvokeTool(id, workflow.NewExecutionInfo(e.wfID, e.execID, e.environment, input).WithContext(e.nodeCtx))
		if err != nil {
			return toolOutcome{err: scrubAll(err.Error(), bt.secrets)}
		}
		if result.Async {
			return toolOutcome{err: "tool is asynchronous and not supported by the agent"}
		}
		data := result.Output.Data
		if isBound {
			data, _ = scrubData(data, bt.secrets).(map[string]any)
		}
		if result.Output.Status == workflow.FunctionError {
			return toolOutcome{err: fmt.Sprintf("tool returned an error: %v", data)}
		}
		return toolOutcome{data: data}
	}
}

// addFunctionTool offers a Fuse function to the model, replacing an earlier offer of the same name.
func (e *agentExecutor) addFunctionTool(d ToolDescriptor) {
	e.removeTool(d.MangledName)
	e.offered = append(e.offered, &agentTool{
		name:        d.MangledName,
		id:          d.FunctionID,
		description: d.Description,
		parameters:  d.Parameters,
		call:        e.functionCall(d.FunctionID),
		trace:       e.trace,
	})
}

// addFunctionTools offers the eligible functions, optionally filtered by an allowlist of full
// function ids.
func (e *agentExecutor) addFunctionTools(descriptors []ToolDescriptor, allowed map[string]struct{}) {
	for _, d := range descriptors {
		if allowed == nil && d.OptIn {
			continue
		}
		if allowed != nil {
			if _, ok := allowed[d.FunctionID]; !ok {
				continue
			}
		}
		e.addFunctionTool(d)
	}
}

// removeTool drops an already offered tool with the given name.
func (e *agentExecutor) removeTool(name string) {
	kept := e.offered[:0]
	for _, t := range e.offered {
		if t.name != name {
			kept = append(kept, t)
		}
	}
	e.offered = kept
}

// hasTool reports whether a tool with the given name is offered.
func (e *agentExecutor) hasTool(name string) bool {
	for _, t := range e.offered {
		if t.name == name {
			return true
		}
	}
	return false
}

// plainJSON renders a tool result as the plain JSON the model reads, so that types with their own
// encoding, such as redacted secrets, never go through as Go values.
func plainJSON(data map[string]any) map[string]any {
	b, err := json.Marshal(data)
	if err != nil {
		return map[string]any{"result": fmt.Sprintf("%v", data)}
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}
