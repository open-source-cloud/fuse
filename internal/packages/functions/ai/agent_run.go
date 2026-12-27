package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Saved agent runs (ADR-0070). After a restart the engine runs the agent node again with the same
// execution id. The agent then reads its session and goes on from the last stored turn.

const (
	// repeatRefused is what the model reads when it asks for a cut off call again.
	repeatRefused = "not run: the same call was cut off before and may already have taken effect"
	// toolCrashed hides the panic text, which may hold anything the tool was working with.
	toolCrashed = "the tool failed with an internal error"
)

// agentRun is the saved side of one agent run.
type agentRun struct {
	store    agents.Store
	stepKey  string // the key of the agent step (ADR-0106)
	key      agents.RunKey
	session  agents.SessionKey
	sessions session.Service

	used llm.Usage
	// worked is the time earlier processes spent on the run, and countedAt the moment up to which
	// this one has added its own.
	worked    time.Duration
	countedAt time.Time

	turn     int            // the model turn whose calls are running, from 1
	seen     map[string]int // how often a call id came up in this turn
	recorded map[callKey]agents.ToolCall
	unknown  map[string]struct{} // fingerprints of the calls that were cut off

	open       []string // calls of this turn that have no outcome yet
	sideBySide bool     // the open calls are all sub-workflows

	// failure ends the run: its state could not be saved, or another executor has it.
	failure error
}

type callKey struct {
	turn int
	id   string
}

// openRun loads the run of a node execution, or starts it.
func openRun(ctx context.Context, store agents.Store, execInfo *workflow.ExecutionInfo) (*agentRun, error) {
	now := time.Now()
	r := &agentRun{
		store:     store,
		stepKey:   execInfo.StepKey,
		key:       agents.RunKey{WorkflowID: execInfo.WorkflowID, ExecID: execInfo.ExecID},
		session:   agents.RunSessionKey(execInfo.ExecID),
		sessions:  agents.NewSessionService(store),
		countedAt: now,
		seen:      make(map[string]int),
		recorded:  make(map[callKey]agents.ToolCall),
		unknown:   make(map[string]struct{}),
	}
	run, err := store.StartRun(ctx, r.key, now)
	if err != nil {
		return nil, fmt.Errorf("start run: %w", err)
	}
	r.used, r.worked = run.Usage, run.Worked
	err = store.CreateSession(ctx, agents.Session{Key: r.session, WorkflowID: r.key.WorkflowID, UpdatedAt: now})
	if err != nil && !errors.Is(err, agents.ErrSessionExists) {
		return nil, fmt.Errorf("create session: %w", err)
	}
	calls, err := store.Calls(ctx, r.key)
	if err != nil {
		return nil, fmt.Errorf("load tool calls: %w", err)
	}
	for _, c := range calls {
		r.recorded[callKey{c.Turn, c.CallID}] = c
		if c.Status == agents.CallUnknown {
			r.unknown[c.Fingerprint] = struct{}{}
		}
	}
	return r, nil
}

// addUsage saves the tokens of a model call and the time since the last save.
func (r *agentRun) addUsage(ctx context.Context, usage llm.Usage) {
	now := time.Now()
	worked := now.Sub(r.countedAt)
	if err := r.store.AddUsage(context.WithoutCancel(ctx), r.key, usage, worked); err != nil {
		log.Warn().Err(err).Str("workflowID", r.key.WorkflowID.String()).Msg("ai/agent: could not save the usage of a run")
		return
	}
	r.countedAt = now
}

// beginTurn starts the numbering of the calls the next model turn asks for.
func (r *agentRun) beginTurn(turn int) {
	r.turn = turn
	r.open, r.sideBySide = nil, false
	clear(r.seen)
}

// fail ends the run with an error. The first one wins.
func (r *agentRun) fail(err error) {
	if r.failure == nil {
		r.failure = err
	}
}

// call runs a tool for the model, at most once. A call an earlier process already answered returns
// that answer. One it started and did not finish runs again only when the tool is repeatable.
func (r *agentRun) call(ctx context.Context, t *agentTool, callID string, args map[string]any) toolOutcome {
	if r.failure != nil {
		return toolOutcome{err: r.failure.Error()}
	}
	record := agents.ToolCall{
		Run: r.key, Turn: r.turn, CallID: r.uniqueID(callID), Tool: t.id,
		Fingerprint: fingerprint(t.id, args), Status: agents.CallRunning, StartedAt: time.Now(),
	}
	if earlier, ok := r.recorded[callKey{record.Turn, record.CallID}]; ok {
		if earlier.Status != agents.CallRunning {
			out := savedOutcome(earlier)
			if t.slow != nil {
				out = t.slow.scrub(out)
			}
			return out
		}
		if t.slow != nil {
			return r.hold(t, record.CallID)
		}
		if !t.repeatable {
			r.unknown[record.Fingerprint] = struct{}{}
			return r.finish(ctx, record, agents.CallUnknown, toolOutcome{err: agents.OutcomeUnknown})
		}
	} else {
		if !r.startsBeside(t) {
			return r.hold(t, record.CallID)
		}
		if _, cutOff := r.unknown[record.Fingerprint]; cutOff {
			return toolOutcome{err: repeatRefused}
		}
		if t.asks != nil {
			if out, ok := r.agreed(ctx, t, record, args); !ok {
				return out
			}
		}
		if t.slow != nil {
			return r.request(ctx, t, record, args)
		}
		if err := r.store.StartCall(ctx, record); err != nil {
			err = fmt.Errorf("save tool call: %w", err)
			r.fail(err)
			return toolOutcome{err: err.Error()}
		}
	}

	out := t.run(ctx, r.keyOf(record), args)
	status := agents.CallSucceeded
	if out.err != "" {
		status = agents.CallFailed
	}
	return r.finish(ctx, record, status, out)
}

// finish saves the outcome of a call, even when the run is out of time.
func (r *agentRun) finish(ctx context.Context, record agents.ToolCall, status agents.CallStatus, out toolOutcome) toolOutcome {
	now := time.Now()
	record.Status, record.FinishedAt, record.Error = status, &now, out.err
	if status == agents.CallSucceeded {
		result, err := json.Marshal(plainJSON(out.data))
		if err != nil {
			r.fail(fmt.Errorf("encode tool result: %w", err))
			return toolOutcome{err: r.failure.Error()}
		}
		record.Result = result
	}
	if err := r.store.FinishCall(context.WithoutCancel(ctx), record); err != nil {
		r.fail(fmt.Errorf("save tool result: %w", err))
	}
	return out
}

// keyOf returns the step key of a call. An agent may pay two bills in one step, so each call has its own.
func (r *agentRun) keyOf(c agents.ToolCall) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, fmt.Appendf(nil, "%s/%d/%s", r.stepKey, c.Turn, c.CallID)).String()
}

// uniqueID tells apart the calls of one turn when the model gave them the same id.
func (r *agentRun) uniqueID(callID string) string {
	r.seen[callID]++
	if n := r.seen[callID]; n > 1 {
		return fmt.Sprintf("%s#%d", callID, n)
	}
	return callID
}

func savedOutcome(c agents.ToolCall) toolOutcome {
	if c.Status != agents.CallSucceeded {
		return toolOutcome{err: c.Error}
	}
	var data map[string]any
	if err := json.Unmarshal(c.Result, &data); err != nil {
		return toolOutcome{err: "the saved result of this call could not be read"}
	}
	return toolOutcome{data: data}
}

// fingerprint is equal for calls of the same tool with the same arguments.
func fingerprint(toolID string, args map[string]any) string {
	if args == nil {
		args = map[string]any{} // no arguments: empty from a model, nil from a stored session
	}
	b, _ := json.Marshal([]any{toolID, args}) // the model's arguments came from JSON; map keys are sorted
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// agentHistory is where an earlier process left the run.
type agentHistory struct {
	contents []*genai.Content
	turns    int                   // model turns so far
	pending  []*genai.FunctionCall // calls of the last turn without an answer
	answered []string              // ids of the calls of the last turn with one
	answer   *genai.Content        // the final answer, when the model already gave it
}

// history reads the stored session.
func (r *agentRun) history(ctx context.Context) (*agentHistory, error) {
	stored, err := r.sessions.Get(ctx, &session.GetRequest{AppName: r.session.App, UserID: r.session.User, SessionID: r.session.ID})
	if err != nil {
		return nil, fmt.Errorf("load session: %w", err)
	}
	h := &agentHistory{}
	for event := range stored.Session.Events().All() {
		if event.Content == nil {
			continue
		}
		for _, call := range functionCalls(event.Content) {
			if call.Args == nil { // stored without arguments when they are empty
				call.Args = map[string]any{}
			}
		}
		h.contents = append(h.contents, event.Content)
		if event.Content.Role != genai.RoleModel {
			h.markAnswered(event.Content)
			continue
		}
		h.turns++
		h.pending, h.answered = functionCalls(event.Content), nil
		if len(h.pending) == 0 {
			h.answer = event.Content
		}
	}
	return h, nil
}

// markAnswered takes the calls that content answers off the pending ones.
func (h *agentHistory) markAnswered(content *genai.Content) {
	for _, p := range content.Parts {
		if p == nil || p.FunctionResponse == nil {
			continue
		}
		i := slices.IndexFunc(h.pending, func(call *genai.FunctionCall) bool { return call.ID == p.FunctionResponse.ID })
		if i >= 0 {
			h.pending = slices.Delete(slices.Clone(h.pending), i, i+1)
			h.answered = append(h.answered, p.FunctionResponse.ID)
		}
	}
}

// trace rebuilds the steps earlier processes took.
func (h *agentHistory) trace(t *agentTrace, toolID func(name string) string) {
	calls := make(map[string]*genai.FunctionCall)
	for _, c := range h.contents {
		for _, call := range functionCalls(c) {
			calls[call.ID] = call
		}
		for _, p := range c.Parts {
			if p == nil || p.FunctionResponse == nil {
				continue
			}
			var args map[string]any
			if call := calls[p.FunctionResponse.ID]; call != nil {
				args = call.Args
			}
			t.addResponse(toolID(p.FunctionResponse.Name), args, p.FunctionResponse.Response)
		}
	}
}

// answerPending answers the calls the last process left open, in the order the model asked. It returns
// errWaiting when some of them still have no outcome.
func (e *agentExecutor) answerPending(ctx context.Context, history *agentHistory) (*genai.Content, error) {
	e.saved.beginTurn(history.turns)
	for _, id := range history.answered {
		e.saved.uniqueID(id) // the numbering goes on after them
	}
	answers := &genai.Content{Role: genai.RoleUser}
	for _, call := range history.pending {
		var response map[string]any
		if t := e.findTool(call.Name); t != nil {
			out := e.saved.call(ctx, t, call.ID, call.Args)
			if out.waiting {
				continue
			}
			response = t.respond(call.Args, out)
		} else {
			response = map[string]any{"error": unknownTool(call.Name)}
			e.trace.addError(call.Name, call.Args, unknownTool(call.Name))
		}
		answers.Parts = append(answers.Parts, &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: call.ID, Name: call.Name, Response: response}})
	}
	if e.saved.failure != nil {
		return nil, e.saved.failure
	}
	if len(e.saved.open) > 0 {
		return nil, errWaiting
	}
	return answers, nil
}
