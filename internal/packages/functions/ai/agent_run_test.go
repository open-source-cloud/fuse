package ai

import (
	"context"
	"fmt"
	"iter"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	readFunction = "test/read"
	sendFunction = "test/send"
)

var (
	readDescriptor = ToolDescriptor{FunctionID: readFunction, MangledName: "test__read", Repeatable: true, Parameters: objectSchema(nil)}
	sendDescriptor = ToolDescriptor{FunctionID: sendFunction, MangledName: "test__send", Parameters: objectSchema(nil)}
)

// turnModel answers by the number of model turns in the request, as a real model does after a
// restart. It is safe for the two executors some tests run.
type turnModel struct {
	replies []reply
	calls   atomic.Int32
	mu      sync.Mutex
	last    request
}

func (m *turnModel) JSONSchemaOutput() bool                           { return false }
func (m *turnModel) Name() string                                     { return "stub" }
func (m *turnModel) Capabilities() model.Capabilities                 { return model.Capabilities{} }
func (m *turnModel) Model(context.Context, string) (model.LLM, error) { return m, nil }

func (m *turnModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	m.calls.Add(1)
	turn := 0
	for _, c := range req.Contents {
		if c.Role == genai.RoleModel {
			turn++
		}
	}
	m.mu.Lock()
	m.last = recordRequest(req)
	m.mu.Unlock()
	if turn >= len(m.replies) {
		return (&fakeModel{}).GenerateContent(ctx, req, stream)
	}
	return (&fakeModel{replies: m.replies[turn : turn+1]}).GenerateContent(ctx, req, stream)
}

// agentLife is one node execution that several processes work on, one after the other.
type agentLife struct {
	store  *agents.MemoryStore
	model  *turnModel
	tools  ToolRegistry // the fast tools of countingTools when nil
	input  map[string]any
	wfs    WorkflowStore
	execID workflow.ExecID
	sends  atomic.Int32
	reads  atomic.Int32
	onSend func()   // runs while the send tool works
	keys   []string // the step key of each send
}

func newAgentLife(replies ...reply) *agentLife {
	return &agentLife{
		store: agents.NewMemoryStore(), model: &turnModel{replies: replies},
		input: map[string]any{"input": "collect"}, execID: workflow.NewExecID(1),
	}
}

func (l *agentLife) run() agents.RunKey { return agents.RunKey{WorkflowID: "wf-1", ExecID: l.execID} }

// process starts the node in a new process and returns where its output arrives. With a store that
// blocks, the process never answers, like one that was killed.
func (l *agentLife) process(t *testing.T, store agents.Store) <-chan workflow.FunctionOutput {
	t.Helper()
	var tools ToolRegistry = &countingTools{life: l}
	if l.tools != nil {
		tools = l.tools
	}
	fn := makeAgentFunction(llm.NewStaticRegistry(map[string]llm.Provider{"stub": l.model}, "stub"), tools, NopUsageRecorder{}, Options{Agents: store, Refs: fixedRefs{}, Workflows: l.wfs})
	input, err := workflow.NewFunctionInputWith(l.input)
	require.NoError(t, err)
	done := make(chan workflow.FunctionOutput, 1)
	execInfo := workflow.NewExecutionInfo("wf-1", l.execID, "", input)
	execInfo.Finish = func(out workflow.FunctionOutput) { done <- out }
	_, err = fn(execInfo)
	require.NoError(t, err)
	return done
}

func (l *agentLife) finish(t *testing.T) workflow.FunctionOutput {
	t.Helper()
	return receive(t, l.process(t, l.store))
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		require.Fail(t, "timed out")
		panic("unreachable")
	}
}

type countingTools struct {
	fakeToolRegistry
	life *agentLife
}

func (c *countingTools) ListTools() []ToolDescriptor {
	return []ToolDescriptor{readDescriptor, sendDescriptor}
}

func (c *countingTools) InvokeTool(id string, info *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	if id == readFunction {
		c.life.reads.Add(1)
		return workflow.NewFunctionResultSuccessWith(map[string]any{"rows": 2}), nil
	}
	c.life.sends.Add(1)
	c.life.keys = append(c.life.keys, info.StepKey)
	if c.life.onSend != nil {
		c.life.onSend()
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"sent": true}), nil
}

// killingStore stops its process for good at the nth write, before or after the write happens.
type killingStore struct {
	agents.Store
	at     int32
	after  bool
	writes atomic.Int32
	killed chan struct{}
}

func (s *killingStore) write(do func() error) error {
	if s.writes.Add(1) != s.at {
		return do()
	}
	if s.after {
		_ = do()
	}
	close(s.killed)
	select {}
}

func (s *killingStore) StartRun(ctx context.Context, key agents.RunKey, at time.Time) (run *agents.Run, err error) {
	err = s.write(func() error { run, err = s.Store.StartRun(ctx, key, at); return err })
	return run, err
}

func (s *killingStore) CreateSession(ctx context.Context, session agents.Session) error {
	return s.write(func() error { return s.Store.CreateSession(ctx, session) })
}

func (s *killingStore) AppendEvent(ctx context.Context, key agents.SessionKey, e agents.Event, state []agents.StateValue) error {
	return s.write(func() error { return s.Store.AppendEvent(ctx, key, e, state) })
}

func (s *killingStore) StartCall(ctx context.Context, call agents.ToolCall) error {
	return s.write(func() error { return s.Store.StartCall(ctx, call) })
}

func (s *killingStore) FinishCall(ctx context.Context, call agents.ToolCall) error {
	return s.write(func() error { return s.Store.FinishCall(ctx, call) })
}

func twoCalls(first, second *genai.Part) reply {
	return reply{parts: []*genai.Part{first, second}, usage: llm.Usage{PromptTokens: 2, CompletionTokens: 2, TotalTokens: 4}}
}

// TestAgentRun_KilledAtEveryWrite kills the engine at each write of a run, before and after it
// happens. The next process must finish the run, and never send twice.
func TestAgentRun_KilledAtEveryWrite(t *testing.T) {
	script := []reply{
		twoCalls(toolCallPart("1", "test__read", `{}`), toolCallPart("2", "test__send", `{"to":"ana"}`)),
		toolCallResponse("1", "test__read", `{}`), // the same call id again
		finalAnswer("done"),
	}
	whole := newAgentLife(script...)
	counter := &killingStore{Store: whole.store}
	require.Equal(t, "done", receive(t, whole.process(t, counter)).Data["output"])
	require.Equal(t, int32(1), whole.sends.Load())
	total := counter.writes.Load()
	require.Greater(t, total, int32(10))

	for at := int32(1); at <= total; at++ {
		for _, after := range []bool{false, true} {
			t.Run(fmt.Sprintf("write %d, after=%v", at, after), func(t *testing.T) {
				t.Parallel()
				l := newAgentLife(script...)
				store := &killingStore{Store: l.store, at: at, after: after, killed: make(chan struct{})}
				l.process(t, store)
				receive(t, store.killed)

				out := l.finish(t)

				require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
				assert.Equal(t, "done", out.Data["output"])
				assert.Len(t, out.Data["steps"], 3)
				assert.LessOrEqual(t, l.sends.Load(), int32(1), "an action must not be repeated")
				calls, err := l.store.Calls(t.Context(), l.run())
				require.NoError(t, err)
				require.Len(t, calls, 3)
				if calls[1].Status == agents.CallSucceeded {
					assert.Equal(t, int32(1), l.sends.Load(), "a call counts as done only when it ran")
				} else {
					assert.Equal(t, agents.CallUnknown, calls[1].Status)
				}
			})
		}
	}
}

// killedWhileSending returns a run whose process died while the send tool was working.
func killedWhileSending(t *testing.T, replies ...reply) *agentLife {
	t.Helper()
	l := newAgentLife(replies...)
	started := make(chan struct{})
	l.onSend = func() { close(started); select {} }
	l.process(t, l.store)
	receive(t, started)
	l.onSend = nil
	return l
}

func TestAgentRun_CutOffActionIsReportedAndRefused(t *testing.T) {
	l := killedWhileSending(t,
		toolCallResponse("1", "test__send", `{"to":"ana"}`),
		toolCallResponse("2", "test__send", `{"to":"ana"}`), // the model insists
		toolCallResponse("3", "test__send", `{"to":"bia"}`),
		finalAnswer("not confirmed"),
	)

	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, int32(2), l.sends.Load(), "ana once, bia once")
	steps := out.Data["steps"].([]map[string]any)
	require.Len(t, steps, 3)
	assert.Equal(t, agents.OutcomeUnknown, steps[0]["error"])
	assert.Equal(t, repeatRefused, steps[1]["error"])
	assert.Equal(t, map[string]any{"sent": true}, steps[2]["result"])
}

func TestAgentRun_CutOffActionWithoutArgumentsIsRefused(t *testing.T) {
	l := killedWhileSending(t,
		toolCallResponse("1", "test__send", `{}`), toolCallResponse("2", "test__send", `{}`), finalAnswer("not confirmed"))

	require.Equal(t, workflow.FunctionSuccess, l.finish(t).Status)

	assert.Equal(t, int32(1), l.sends.Load())
}

func TestAgentRun_RefusalSurvivesAnotherRestart(t *testing.T) {
	l := killedWhileSending(t,
		toolCallResponse("1", "test__send", `{"to":"ana"}`),
		toolCallResponse("2", "test__send", `{"to":"ana"}`),
		finalAnswer("not confirmed"),
	)
	// The second process dies right after it stored the unknown outcome: writes are run, session,
	// outcome.
	store := &killingStore{Store: l.store, at: 3, after: true, killed: make(chan struct{})}
	l.process(t, store)
	receive(t, store.killed)

	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, int32(1), l.sends.Load())
}

func TestAgentRun_TwoExecutorsOneAnswer(t *testing.T) {
	// The old process was only slow, not dead: when its tool returns, another one has the run.
	l := newAgentLife(toolCallResponse("1", "test__send", `{}`), finalAnswer("done"))
	started, release := make(chan struct{}), make(chan struct{})
	l.onSend = func() { close(started); <-release }
	old := l.process(t, l.store)
	receive(t, started)

	out := l.finish(t)
	close(release)

	assert.Equal(t, "done", out.Data["output"])
	assert.Equal(t, int32(1), l.sends.Load())
	select {
	case late := <-old:
		assert.Fail(t, "the old process must stay silent", "%v", late)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestAgentRun_LimitsCountEveryProcess(t *testing.T) {
	loop := []reply{
		toolCallResponse("1", "test__send", `{"n":1}`), toolCallResponse("1", "test__send", `{"n":2}`),
		toolCallResponse("1", "test__send", `{"n":3}`), finalAnswer("done"),
	}
	t.Run("iterations", func(t *testing.T) {
		l := killedWhileSending(t, loop...)
		l.input["maxIterations"] = 2

		out := l.finish(t)

		assert.Equal(t, workflow.FunctionError, out.Status)
		assert.Contains(t, out.Data["error"], errMaxIterations.Error())
		assert.Equal(t, int32(2), l.model.calls.Load())
	})
	t.Run("time", func(t *testing.T) {
		l := killedWhileSending(t, loop...)
		l.input["timeout"] = "1h"
		require.NoError(t, l.store.AddUsage(t.Context(), l.run(), llm.Usage{}, time.Hour))

		out := l.finish(t)

		assert.Equal(t, workflow.FunctionError, out.Status)
		assert.Contains(t, out.Data["error"], errOutOfTime.Error())
	})
	t.Run("usage", func(t *testing.T) {
		l := killedWhileSending(t, loop...)

		out := l.finish(t)

		require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
		assert.Equal(t, 14, out.Data["usage"].(map[string]any)["totalTokens"], "three calls of 4 tokens and the answer of 2")
	})
}

func TestAgentRun_FinishedRunAnswersAgainWithoutTheModel(t *testing.T) {
	// The engine died after the answer was stored and before the node was marked as done.
	l := newAgentLife(toolCallResponse("1", "test__send", `{}`), finalAnswer("done"))
	first := l.finish(t)

	second := l.finish(t)

	assert.Equal(t, first.Data["output"], second.Data["output"])
	assert.Equal(t, first.Data["steps"], second.Data["steps"])
	assert.Equal(t, int32(2), l.model.calls.Load())
	assert.Equal(t, int32(1), l.sends.Load())
}

func TestAgentRun_CallsWithTheSameID(t *testing.T) {
	l := newAgentLife(twoCalls(toolCallPart("1", "test__send", `{"n":1}`), toolCallPart("1", "test__send", `{"n":2}`)), finalAnswer("done"))

	out := l.finish(t)

	assert.Equal(t, "done", out.Data["output"])
	assert.Equal(t, int32(2), l.sends.Load())
	assert.NotEqual(t, l.keys[0], l.keys[1], "one step may pay two bills")
	assert.NotContains(t, l.keys, l.execID.String())
}

func TestAgent_InvalidTimeout(t *testing.T) {
	for _, timeout := range []string{"soon", "-1m", "721h"} {
		_, out := runAgent(t, registryWith(&fakeModel{}), &fakeToolRegistry{}, map[string]any{"input": "x", "timeout": timeout})
		assert.Equal(t, workflow.FunctionError, out.Status, timeout)
	}
}
