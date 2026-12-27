package ai

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/rs/zerolog/log"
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
	// waiting is true for a call without an outcome yet, or one held back until those have theirs.
	waiting bool
}

// agentTool offers one Fuse function or MCP server tool to the model as an adk-go tool.
type agentTool struct {
	// name is what the model calls; id is what the step trace shows.
	name        string
	id          string
	description string
	parameters  map[string]any
	// repeatable tools may run again when a restart cut them off, because they change nothing or
	// running them twice has the effect of running them once.
	repeatable bool
	// slow is set for a tool the engine runs while the agent is stopped.
	slow *slowCall
	// function is set for a Fuse function, and not for the tools of an MCP server or of the agent itself.
	function *ToolDescriptor
	// hidden is true for a tool that the model reads only after it found it.
	hidden bool
	// group is what tool_find calls the tools of an account.
	group string
	// savesTo is the input that names the file the function saves.
	savesTo string
	// outside is set for a tool of an MCP server that may change something there.
	outside bool
	// asks returns what a person has to agree to before a call, or nil. It is set only with confirm.
	asks  func(args map[string]any) *personQuestion
	call  func(ctx context.Context, stepKey string, args map[string]any) toolOutcome
	trace *agentTrace
	saved *agentRun
}

// Name returns the name the model calls the tool by.
func (t *agentTool) Name() string { return t.name }

// Description returns what the model reads about the tool.
func (t *agentTool) Description() string { return t.description }

// IsLongRunning tells adk-go to stop the run after a turn that calls the tool, because the call may have to wait.
func (t *agentTool) IsLongRunning() bool { return t.slow != nil || t.asks != nil }

// DefersResponse lets a call stay without an answer: a slow one, or one held back behind it.
func (t *agentTool) DefersResponse() bool { return true }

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
	out := t.saved.call(ctx, t, ctx.FunctionCallID(), args)
	if out.waiting {
		return nil, nil
	}
	return t.respond(args, out), nil
}

// run calls the tool. A panic becomes a failure the model reads.
func (t *agentTool) run(ctx context.Context, stepKey string, args map[string]any) (out toolOutcome) {
	defer func() {
		if r := recover(); r != nil {
			log.Error().Str("tool", t.id).Msg("ai/agent: a tool panicked")
			out = toolOutcome{err: toolCrashed}
		}
	}()
	return t.call(ctx, stepKey, args)
}

// respond traces an outcome and returns what the model reads.
func (t *agentTool) respond(args map[string]any, out toolOutcome) map[string]any {
	if out.err != "" {
		t.trace.addError(t.id, args, out.err)
		return map[string]any{"error": out.err}
	}
	t.trace.add(map[string]any{"tool": t.id, "arguments": args, "result": out.data})
	return plainJSON(out.data)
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

// addResponse adds a step from what the model read about a call.
func (t *agentTrace) addResponse(toolID string, args, response map[string]any) {
	if msg, ok := response["error"].(string); ok && len(response) == 1 {
		t.addError(toolID, args, msg)
		return
	}
	t.add(map[string]any{"tool": toolID, "arguments": args, "result": response})
}

// unknownTool is what the model reads about a tool that was not offered.
func unknownTool(name string) string { return fmt.Sprintf("unknown or disallowed tool %q", name) }

// onToolError answers a call adk-go could not run: a tool that was not offered, or one that panicked.
// The panic text may hold anything the tool was working with, so neither the model nor the trace
// gets it.
func (e *agentExecutor) onToolError(_ agent.Context, t tool.Tool, args map[string]any, _ error) (map[string]any, error) {
	id, msg := t.Name(), unknownTool(t.Name())
	if known, ok := t.(*agentTool); ok {
		id, msg = known.id, toolCrashed
	}
	e.trace.addError(id, args, msg)
	return map[string]any{"error": msg}, nil
}

// functionCall returns the call of a Fuse function. Bound inputs (issue #159) are merged after the
// model wrote its arguments and never reach the step trace.
func (e *agentExecutor) functionCall(t *agentTool, id, name string) func(context.Context, string, map[string]any) toolOutcome {
	return func(_ context.Context, stepKey string, args map[string]any) toolOutcome {
		callArgs := args
		bt, isBound := e.bound[name]
		if isBound {
			// Only what the tool offers: a model must not say where a bound password is sent.
			callArgs = offeredArguments(t.parameters, args)
			if err := t.placeFile(callArgs, e.wfID.String()); err != nil {
				return toolOutcome{err: err.Error()}
			}
			callArgs = bt.withBindings(callArgs)
		}
		input, err := workflow.NewFunctionInputWith(callArgs)
		if err != nil {
			return toolOutcome{err: fmt.Sprintf("failed to build tool input: %v", err)}
		}
		info := workflow.NewExecutionInfo(e.wfID, e.execID, e.environment, input).WithContext(e.nodeCtx)
		info.StepKey = stepKey
		result, err := e.tools.InvokeTool(id, info)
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
func (e *agentExecutor) addFunctionTool(d ToolDescriptor) *agentTool {
	e.removeTool(d.MangledName)
	t := &agentTool{
		name:        d.MangledName,
		id:          d.FunctionID,
		description: d.Description,
		parameters:  d.Parameters,
		repeatable:  d.Repeatable,
		function:    &d,
		trace:       e.trace,
		saved:       e.saved,
	}
	t.call = e.functionCall(t, d.FunctionID, d.MangledName)
	if d.Slow {
		t.slow = &slowCall{functionID: d.FunctionID, restartable: d.Restartable}
	}
	e.offered = append(e.offered, t)
	return t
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

// findTool returns the offered tool with the given name, or nil.
func (e *agentExecutor) findTool(name string) *agentTool {
	for _, t := range e.offered {
		if t.name == name {
			return t
		}
	}
	return nil
}

// toolID returns the id the step trace shows for a tool name.
func (e *agentExecutor) toolID(name string) string {
	if t := e.findTool(name); t != nil {
		return t.id
	}
	return name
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
