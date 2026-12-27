package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Slow tools (ADR-0071): a sleep, a wait for an event, an approval, a sub-workflow or another async
// function. The agent only writes down what it wants and stops. The engine runs the call and
// starts the agent again, with the same execution id, when the outcome is there. No goroutine waits,
// so a call may take days and a restart changes nothing.

// maxToolSleep is the longest sleep or wait a model may ask for.
const maxToolSleep = 30 * 24 * time.Hour

var (
	// errWaiting ends a run that has slow calls open. It is not a failure.
	errWaiting = errors.New("waiting for slow tools")

	// errTurnRefused makes adk-go stop before a model turn. The run says why.
	errTurnRefused = errors.New("the next turn does not start")

	errSleepDuration = fmt.Errorf("duration must be a duration such as 30s, 15m or 12h, up to %s", maxToolSleep)
	errWaitTimeout   = fmt.Errorf("timeout must be a duration such as 30m or 24h, up to %s", maxToolSleep)
)

// slowCall is what the engine needs to know to run a slow tool.
type slowCall struct {
	functionID  string
	restartable bool
	// bound inputs as the node's author wrote them, with credentials still as references.
	bound map[string]any
	// contextID is the conversation with another agent, for a call that asks one.
	contextID string
	// prepare turns the arguments of a call into the inputs of a function whose bound inputs depend on
	// them. Only the workflows an agent wrote need it.
	prepare func(args map[string]any) (input, bound map[string]any, err error)
	// secrets are removed from what goes back to the model.
	secrets []string
}

// waitFor returns the wait of a call. The arguments keep only the inputs the tool offers, so a model
// cannot fill one it was not shown, such as the server a bound password is sent to.
func (t *agentTool) waitFor(call agents.ToolCall, args map[string]any) (agents.Wait, error) {
	offered := offeredArguments(t.parameters, args)
	w := agents.Wait{
		Call: call, ExecID: workflow.NewExecID(call.Run.ExecID.Thread()), FunctionID: t.slow.functionID,
		State: agents.WaitRequested, Restartable: t.slow.restartable,
	}
	bound := t.slow.bound
	err := t.placeFile(offered, call.Run.WorkflowID.String())
	if err != nil {
		return w, err
	}
	switch t.slow.functionID {
	case system.SleepFullFunctionID:
		d, err := toolDuration(offered, t.slow.bound, "duration")
		if err != nil || d <= 0 {
			return w, errSleepDuration
		}
		w.WakeAt = wakeAt(call.StartedAt, d)
	case system.WaitFullFunctionID:
		d, err := toolDuration(offered, t.slow.bound, "timeout")
		if err != nil || d < 0 {
			return w, errWaitTimeout
		}
		if d > 0 {
			w.WakeAt = wakeAt(call.StartedAt, d)
		}
		w.Reference = uuid.New().String()
	case system.SubWorkflowFullFunctionID:
		w.Reference = workflow.NewID().String()
	case system.AskAgentFullFunctionID:
		w.Reference = workflow.NewID().String()
		if offered, err = askInput(call, w.ExecID, t.slow.contextID, offered); err != nil {
			return w, err
		}
	case system.AgentWorkflowFullFunctionID:
		w.Reference = workflow.NewID().String()
		if offered, bound, err = t.slow.prepare(offered); err != nil {
			return w, err
		}
	case system.TurnOnWorkflowFullFunctionID:
		if offered, bound, err = t.slow.prepare(offered); err != nil {
			return w, err
		}
	}
	if w.Input, err = json.Marshal(offered); err != nil {
		return w, fmt.Errorf("encode arguments: %w", err)
	}
	if bound == nil {
		bound = map[string]any{}
	}
	if w.Bound, err = json.Marshal(bound); err != nil {
		return w, fmt.Errorf("encode bound inputs: %w", err)
	}
	return w, nil
}

func wakeAt(from time.Time, d time.Duration) *time.Time {
	at := from.Add(d).UTC().Truncate(time.Microsecond)
	return &at
}

// toolDuration reads a duration input. A bound value wins, and a missing one is 0.
func toolDuration(args, bound map[string]any, name string) (time.Duration, error) {
	value, ok := bound[name]
	if !ok {
		value = args[name]
	}
	text, _ := value.(string)
	if value == nil || (value == text && strings.TrimSpace(text) == "") {
		return 0, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(text))
	if err != nil {
		return 0, err
	}
	if d > maxToolSleep {
		return 0, errSleepDuration
	}
	return d, nil
}

// offeredArguments keeps the arguments the tool's schema has. A list or an object the model wrote as
// JSON text, which small models do often, is replaced with the value.
func offeredArguments(schema, args map[string]any) map[string]any {
	properties, _ := schema["properties"].(map[string]any)
	out := make(map[string]any, len(args))
	for name, value := range args {
		property, ok := properties[name].(map[string]any)
		if !ok {
			continue
		}
		out[name] = value
		text, isText := value.(string)
		if !isText {
			continue
		}
		switch property["type"] {
		case jsonTypeArray:
			var list []any
			if json.Unmarshal([]byte(text), &list) == nil && list != nil {
				out[name] = list
			}
		case jsonTypeObject:
			var object map[string]any
			if json.Unmarshal([]byte(text), &object) == nil && object != nil {
				out[name] = object
			}
		}
	}
	return out
}

// startsBeside reports whether the engine may run this call together with the ones already open.
// Only other workflows and agents run side by side. Any other call waits for what the model asked for before it,
// since "wait, then send" and "ask, then pay" are often one turn.
func (r *agentRun) startsBeside(t *agentTool) bool {
	return len(r.open) == 0 || (r.sideBySide && t.slow != nil && system.RunsWorkflow(t.slow.functionID))
}

// hold marks a call as open.
func (r *agentRun) hold(t *agentTool, callID string) toolOutcome {
	r.sideBySide = (len(r.open) == 0 || r.sideBySide) && t.slow != nil && system.RunsWorkflow(t.slow.functionID)
	r.open = append(r.open, callID)
	return toolOutcome{waiting: true}
}

// request saves a slow call for the engine to run.
func (r *agentRun) request(ctx context.Context, t *agentTool, record agents.ToolCall, args map[string]any) toolOutcome {
	w, err := t.waitFor(record, args)
	if err != nil {
		return toolOutcome{err: err.Error()} // the model corrects its arguments
	}
	if err := r.store.StartWait(ctx, w); err != nil {
		err = fmt.Errorf("save tool call: %w", err)
		r.fail(err)
		return toolOutcome{err: err.Error()}
	}
	return r.hold(t, record.CallID)
}

// scrub removes the bound credentials from the outcome of a slow call.
func (c *slowCall) scrub(out toolOutcome) toolOutcome {
	data, _ := scrubData(out.data, c.secrets).(map[string]any)
	return toolOutcome{data: data, err: scrubAll(out.err, c.secrets)}
}
