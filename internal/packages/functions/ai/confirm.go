package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Asking a person first (ADR-0116). With confirm, a call that changes something outside the engine is written down
// as a question and the agent stops, as for a slow tool. The call runs only after somebody answered yes. The
// question is an awakeable, so nobody but a caller of the API can answer it, and never the model.

const (
	// ConfirmKey is the field of a wait's input that holds the question.
	ConfirmKey = "confirm"
	// confirmTool is the name the question has among the calls of a run.
	confirmTool = "confirm"
	// confirmSuffix tells the question apart from its call, which has the same id.
	confirmSuffix = "?confirm"
	// confirmTimeout is how long a question stays open.
	confirmTimeout = 24 * time.Hour
	// maxConfirmNote caps what a person may say with their answer.
	maxConfirmNote = 2000
)

const (
	confirmRefused = "not run: the person said no. Do not try it again in another way; ask what they want instead"
	confirmTimeUp  = "not run: nobody answered in time. Say so, and offer to do it when the person is back"
	confirmChanged = "not run: what the person agreed to changed in the meantime, so ask again"
)

// ErrConfirmNotSaved is returned when a question could not be stored.
var ErrConfirmNotSaved = errors.New("save the question")

// personQuestion is what a person reads before a call runs.
type personQuestion struct {
	// about is added to the tool and its arguments, such as the steps of a workflow that act.
	about map[string]any
	// version changes with what would run, when the arguments alone do not say it.
	version any
}

// acts reports whether a call with these arguments changes something outside.
func (effect Effect) acts(method any) bool {
	switch effect {
	case EffectNone:
		return false
	case EffectByMethod:
		if method == nil {
			return false // GET
		}
		text, isText := method.(string)
		text = strings.ToUpper(strings.TrimSpace(text))
		return !isText || !slices.Contains([]string{"", http.MethodGet, http.MethodHead}, text)
	default:
		return true
	}
}

// askFirst makes the tools that act ask a person, once all tools of the agent are known.
func (e *agentExecutor) askFirst() {
	if !e.confirm {
		return
	}
	for _, t := range e.offered {
		switch {
		case t.function != nil && t.function.Effect != EffectNone:
			t.asks = askAbout(t.function.Effect)
		case t.outside:
			t.asks = askAbout(EffectActs)
		case t.name == toolWorkflowRun:
			t.asks = e.workflows.askToRun
		default:
			continue
		}
		t.description += " A person is asked before this changes anything, so do not ask for permission yourself: call it."
	}
}

func askAbout(effect Effect) func(map[string]any) *personQuestion {
	return func(args map[string]any) *personQuestion {
		if !effect.acts(args["method"]) {
			return nil
		}
		return &personQuestion{}
	}
}

// askToRun asks before a run of a workflow that has steps that act. A call that cannot run is not asked about.
func (w *workflowWriter) askToRun(args map[string]any) *personQuestion {
	_, doc, err := w.find(args)
	if err != nil {
		return nil
	}
	acting := doc.actingSteps(w.steps)
	if len(acting) == 0 {
		return nil
	}
	return &personQuestion{about: map[string]any{"steps": acting}, version: plainValue(doc)}
}

// actingSteps lists the nodes that change something outside.
func (d *workflowDoc) actingSteps(steps map[string]workflowStep) []any {
	var acting []any
	for _, node := range d.Nodes {
		step, known := steps[node.Function]
		if known && !step.effect.acts(d.method(node.ID)) {
			continue
		}
		acting = append(acting, map[string]any{"id": node.ID, "function": node.Function})
	}
	return acting
}

// method returns the method input of a node when it is always the same. Anything else could be any method.
func (d *workflowDoc) method(nodeID string) any {
	var method any
	for _, edge := range d.Edges {
		if edge.To != nodeID {
			continue
		}
		for _, m := range edge.Input {
			switch {
			case m.MapTo != "method":
			case m.Source != mappingSchema || (method != nil && method != m.Value):
				return false // not a method, so it counts as one that acts
			default:
				method = m.Value
			}
		}
	}
	return method
}

// agreed reports whether a call may run now. When it may not, the outcome says why, or that it waits.
func (r *agentRun) agreed(ctx context.Context, t *agentTool, record agents.ToolCall, args map[string]any) (toolOutcome, bool) {
	args = offeredArguments(t.parameters, args)
	q := t.asks(args)
	if q == nil {
		return toolOutcome{}, true
	}
	if len(r.open) > 0 {
		return r.holdQuestion(record.CallID), false // one question at a time
	}
	ask := record
	ask.CallID, ask.Tool = record.CallID+confirmSuffix, confirmTool
	ask.Fingerprint = fingerprint(confirmTool, map[string]any{"tool": t.id, "arguments": args, "version": q.version})
	if earlier, asked := r.recorded[callKey{ask.Turn, ask.CallID}]; asked {
		if earlier.Status == agents.CallRunning {
			return r.holdQuestion(record.CallID), false
		}
		if refusal := readAnswer(savedOutcome(earlier)); refusal != "" {
			return toolOutcome{err: refusal}, false
		}
		if earlier.Fingerprint != ask.Fingerprint {
			return toolOutcome{err: confirmChanged}, false
		}
		return toolOutcome{}, true
	}

	shown := map[string]any{"tool": t.name, "function": t.id, "arguments": args}
	for name, value := range q.about {
		shown[name] = value
	}
	input, err := json.Marshal(map[string]any{ConfirmKey: shown})
	if err != nil {
		return toolOutcome{err: fmt.Sprintf("encode arguments: %v", err)}, false
	}
	err = r.store.StartWait(ctx, agents.Wait{
		Call: ask, ExecID: workflow.NewExecID(ask.Run.ExecID.Thread()), FunctionID: system.WaitFullFunctionID,
		State: agents.WaitRequested, Reference: uuid.New().String(), WakeAt: wakeAt(ask.StartedAt, confirmTimeout),
		Input: input, Bound: []byte("{}"),
	})
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrConfirmNotSaved, err)
		r.fail(err)
		return toolOutcome{err: err.Error()}, false
	}
	return r.holdQuestion(record.CallID), false
}

func (r *agentRun) holdQuestion(callID string) toolOutcome {
	r.sideBySide = false
	r.open = append(r.open, callID)
	return toolOutcome{waiting: true}
}

// readAnswer returns why a call may not run, or nothing. Only a clear yes is one.
func readAnswer(out toolOutcome) string {
	if out.err != "" {
		return confirmTimeUp
	}
	if timedOut, _ := out.data["timedOut"].(bool); timedOut {
		return confirmTimeUp
	}
	data, _ := out.data["data"].(map[string]any)
	if approved, _ := data["approved"].(bool); approved {
		return ""
	}
	note, _ := data["note"].(string)
	if note = strings.TrimSpace(note); note == "" {
		return confirmRefused
	}
	if runes := []rune(note); len(runes) > maxConfirmNote {
		note = string(runes[:maxConfirmNote])
	}
	return confirmRefused + ". They said: " + note
}
