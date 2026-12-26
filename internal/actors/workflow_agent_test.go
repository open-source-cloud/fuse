package actors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/tracing"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const slowFunction = "test/pkg/slow"

// timedMessage is a message a handler sent to itself for later.
type timedMessage struct {
	message messaging.Message
	after   time.Duration
}

type agentProcess struct {
	subwfProcess
	timers []timedMessage
}

func (p *agentProcess) PID() gen.PID { return gen.PID{} }
func (p *agentProcess) SendAfter(_ any, message any, after time.Duration) (gen.CancelFunc, error) {
	p.timers = append(p.timers, timedMessage{message.(messaging.Message), after})
	return func() bool { return true }, nil
}

// agentFlow is a workflow start -> agent -> pay. The tests play the agent: they save its slow calls and
// report that it stopped.
type agentFlow struct {
	workflows  repositories.WorkflowRepository
	journal    repositories.JournalRepository
	approvals  *repositories.MemoryApprovalRepository
	awakeables repositories.AwakeableRepository
	graphs     repositories.GraphRepository
	agents     *agents.MemoryStore
	handler    *WorkflowHandler
	process    *agentProcess
	agentExec  workflow.ExecID
}

func agentFlowGraph(t *testing.T) *internalworkflow.Graph {
	t.Helper()
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: "ask-agent", Name: "ask-agent",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "start", Function: "fuse/pkg/debug/nil"},
			{ID: "agent", Function: "fuse/pkg/ai/agent"},
			{ID: "pay", Function: "fuse/pkg/debug/nil"},
		},
		Edges: []*internalworkflow.EdgeSchema{
			{ID: "e1", From: "start", To: "agent"},
			{ID: "e2", From: "agent", To: "pay"},
		},
	})
	require.NoError(t, err)
	return graph
}

func startAgentFlow(t *testing.T) *agentFlow {
	t.Helper()
	f := &agentFlow{
		workflows: repositories.NewMemoryWorkflowRepository(), journal: repositories.NewMemoryJournalRepository(),
		approvals: repositories.NewMemoryApprovalRepository(), awakeables: repositories.NewMemoryAwakeableRepository(),
		graphs: repositories.NewMemoryGraphRepository(), agents: agents.NewMemoryStore(),
	}
	require.NoError(t, f.graphs.Save(subwfChildGraph(t)))
	wf := internalworkflow.New(workflow.NewID(), agentFlowGraph(t), "staging")
	require.NoError(t, f.workflows.Save(wf))
	f.load(t, wf)
	start := wf.Trigger().(*workflowactions.RunFunctionAction)
	f.result(t, start.FunctionExecID, workflow.NewFunctionResultSuccess())
	f.agentExec = currentExecOf(t, wf, "agent")
	f.result(t, f.agentExec, workflow.NewFunctionResultAsync())
	_, err := f.agents.StartRun(t.Context(), f.run(), time.Now())
	require.NoError(t, err)
	return f
}

func (f *agentFlow) run() agents.RunKey {
	return agents.RunKey{WorkflowID: f.handler.workflow.ID(), ExecID: f.agentExec}
}

func (f *agentFlow) load(t *testing.T, wf *internalworkflow.Workflow) {
	t.Helper()
	provider, err := tracing.NewProvider(&config.Config{})
	require.NoError(t, err)
	h, _ := subwfNewHandler(wf, f.workflows, f.journal)
	f.process = &agentProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	h.Process = f.process
	h.graphService = services.NewGraphService(f.graphs, nil)
	h.approvalRepo, h.awakeableRepo, h.agentRepo = f.approvals, f.awakeables, f.agents
	h.waits = make(map[string]string)
	h.parkedAgents = make(map[workflow.ExecID]struct{})
	h.agentWaits = make(map[workflow.ExecID]struct{})
	h.executionTimer = NewExecutionTimer()
	h.tracingProvider = provider
	h.traceRepo = repositories.NewMemoryTraceRepository()
	h.eventBus = events.NewMemoryBus(context.Background())
	h.fuseMetrics = metrics.NewFuseMetrics()
	h.spanCtx = context.Background()
	store := secrets.NewMemorySecretStore()
	require.NoError(t, store.Set(context.Background(), secrets.Scope{Environment: "staging"}, "KEY", "s3cr3t"))
	wf.SetSecretResolver(secrets.NewResolver(store, "staging"))
	f.handler = h
	h.startRootSpan()
}

func (f *agentFlow) deliver(t *testing.T, msg messaging.Message) {
	t.Helper()
	require.NoError(t, f.handler.HandleMessage(gen.PID{}, msg))
}

func (f *agentFlow) result(t *testing.T, execID workflow.ExecID, result workflow.FunctionResult) {
	t.Helper()
	f.deliver(t, messaging.NewFunctionResultMessage(f.handler.workflow.ID(), execID.Thread(), execID, result))
}

// ask saves a slow call as the agent does.
func (f *agentFlow) ask(t *testing.T, w agents.Wait) agents.Wait {
	t.Helper()
	calls, err := f.agents.Calls(t.Context(), f.run())
	require.NoError(t, err)
	w.ExecID, w.State = workflow.NewExecID(f.agentExec.Thread()), agents.WaitRequested
	w.Call = agents.ToolCall{
		Run: f.run(), Turn: 1, CallID: string(rune('a' + len(calls))), Tool: w.FunctionID,
		Status: agents.CallRunning, StartedAt: time.Now(),
	}
	if w.Input == nil {
		w.Input = []byte(`{}`)
	}
	if w.Bound == nil {
		w.Bound = []byte(`{}`)
	}
	require.NoError(t, f.agents.StartWait(t.Context(), w))
	return w
}

// stop reports that the agent stopped to wait.
func (f *agentFlow) stop(t *testing.T) {
	t.Helper()
	f.deliver(t, messaging.NewAsyncFunctionResultMessage(f.handler.workflow.ID(), f.agentExec, workflow.NewFunctionOutput(workflow.FunctionWaiting, nil)))
}

// restart continues the workflow in a new process, where the agent's node runs again and stops again.
func (f *agentFlow) restart(t *testing.T) {
	t.Helper()
	old := f.handler.workflow
	entries, err := f.journal.LoadAll(old.ID().String())
	require.NoError(t, err)
	wf := internalworkflow.New(old.ID(), agentFlowGraph(t), "staging")
	wf.Journal().LoadFrom(entries)
	wf.Resume()
	f.load(t, wf)
	f.stop(t)
}

// started returns the executions sent to the functions of the workflow.
func (f *agentFlow) started() []messaging.ExecuteFunctionMessage {
	var out []messaging.ExecuteFunctionMessage
	for _, s := range f.process.sent {
		if msg, ok := s.message.(messaging.Message); ok && msg.Type == messaging.ExecuteFunction {
			out = append(out, msg.Args.(messaging.ExecuteFunctionMessage))
		}
	}
	return out
}

func (f *agentFlow) triggered() []messaging.TriggerWorkflowMessage {
	var out []messaging.TriggerWorkflowMessage
	for _, s := range f.process.sent {
		if msg, ok := s.message.(messaging.Message); ok && msg.Type == messaging.TriggerWorkflow {
			out = append(out, msg.Args.(messaging.TriggerWorkflowMessage))
		}
	}
	return out
}

// timesWoken counts how often this process started the agent.
func (f *agentFlow) timesWoken() int {
	n := 0
	for _, s := range f.started() {
		if s.ExecID == f.agentExec && s.FunctionID == "fuse/pkg/ai/agent" {
			n++
		}
	}
	return n
}

// outcome returns the saved call of a wait with its decoded result.
func (f *agentFlow) outcome(t *testing.T, w agents.Wait) (agents.ToolCall, map[string]any) {
	t.Helper()
	calls, err := f.agents.Calls(t.Context(), f.run())
	require.NoError(t, err)
	for _, c := range calls {
		if c.CallID != w.Call.CallID {
			continue
		}
		var data map[string]any
		if c.Result != nil {
			require.NoError(t, json.Unmarshal(c.Result, &data))
		}
		return c, data
	}
	require.Fail(t, "call not found")
	return agents.ToolCall{}, nil
}

func sleepUntil(at time.Time) agents.Wait {
	return agents.Wait{FunctionID: system.SleepFullFunctionID, WakeAt: &at}
}

func TestAgentWait_SleepEndsAtItsTimeAlsoAfterARestart(t *testing.T) {
	f := startAgentFlow(t)
	w := f.ask(t, sleepUntil(time.Now().Add(time.Hour)))
	base := f.timesWoken()

	f.stop(t)
	f.stop(t) // reported twice
	require.Len(t, f.process.timers, 1)
	assert.InDelta(t, time.Hour, f.process.timers[0].after, float64(time.Minute))
	assert.Equal(t, internalworkflow.StateSleeping, f.handler.workflow.State())

	f.restart(t)
	require.Len(t, f.process.timers, 1, "the sleep is picked up")
	assert.InDelta(t, time.Hour, f.process.timers[0].after, float64(time.Minute))
	assert.Equal(t, 1, base)
	assert.Zero(t, f.timesWoken())

	call, _ := f.outcome(t, w)
	require.Equal(t, agents.CallRunning, call.Status)
}

func TestAgentWait_AgentGoesOnWhenTheLastCallEnds(t *testing.T) {
	f := startAgentFlow(t)
	done := f.ask(t, sleepUntil(time.Now().Add(-time.Second)))
	soon := time.Now().Add(20 * time.Millisecond)
	f.ask(t, sleepUntil(soon))
	before := f.timesWoken()

	f.stop(t)
	call, data := f.outcome(t, done)
	assert.Equal(t, agents.CallSucceeded, call.Status)
	assert.Equal(t, map[string]any{"slept": true}, data)
	assert.Equal(t, before, f.timesWoken(), "one call is still open")

	time.Sleep(time.Until(soon))
	f.deliver(t, f.process.timers[0].message)
	f.deliver(t, f.process.timers[0].message) // delivered twice

	assert.Equal(t, before+1, f.timesWoken())
	assert.Equal(t, internalworkflow.StateRunning, f.handler.workflow.State())
	// The agent then answers and the workflow goes on, once.
	f.result(t, f.agentExec, workflow.NewFunctionResultAsync())
	f.deliver(t, messaging.NewAsyncFunctionResultMessage(f.handler.workflow.ID(), f.agentExec, workflow.NewFunctionSuccessOutput(nil)))
	pays := 0
	for _, e := range f.handler.workflow.Journal().Entries() {
		if e.Type == internalworkflow.JournalStepStarted && e.FunctionNodeID == "pay" {
			pays++
		}
	}
	assert.Equal(t, 1, pays)
}

func TestAgentWait_OutcomeWhileTheAgentStillRuns(t *testing.T) {
	// After a restart the answer of a person can arrive before the agent stopped again.
	f := startAgentFlow(t)
	w := f.ask(t, agents.Wait{FunctionID: slowFunction})
	before := f.timesWoken()

	f.result(t, w.ExecID, workflow.NewFunctionResultSuccessWith(map[string]any{"n": 1}))
	assert.Equal(t, before, f.timesWoken(), "two agents must not run at once")

	f.stop(t)
	assert.Equal(t, before+1, f.timesWoken())
}

func TestAgentWait_Event(t *testing.T) {
	start := func(t *testing.T, timeout time.Duration) (*agentFlow, agents.Wait) {
		f := startAgentFlow(t)
		at := time.Now().Add(timeout)
		w := f.ask(t, agents.Wait{FunctionID: system.WaitFullFunctionID, Reference: "event-1", WakeAt: &at})
		f.stop(t)
		return f, w
	}

	t.Run("arrives", func(t *testing.T) {
		f, w := start(t, time.Hour)
		pending, err := f.awakeables.FindPending(f.handler.workflow.ID().String())
		require.NoError(t, err)
		require.Len(t, pending, 1, "listed for whoever answers")
		require.NoError(t, f.awakeables.Resolve("event-1", map[string]any{"paid": true}, ""))

		f.deliver(t, messaging.NewAwakeableResolvedMessage(f.handler.workflow.ID(), "event-1", w.ExecID, w.ExecID.Thread(), map[string]any{"paid": true}))

		_, data := f.outcome(t, w)
		assert.Equal(t, map[string]any{"data": map[string]any{"paid": true}, "timedOut": false}, data)
	})
	t.Run("arrives while the engine is down", func(t *testing.T) {
		f, w := start(t, time.Hour)
		require.NoError(t, f.awakeables.Resolve("event-1", map[string]any{"paid": true}, ""))

		f.restart(t)

		_, data := f.outcome(t, w)
		assert.Equal(t, map[string]any{"paid": true}, data["data"])
		assert.Equal(t, 1, f.timesWoken())
	})
	t.Run("never arrives", func(t *testing.T) {
		f, w := start(t, 0)

		call, data := f.outcome(t, w)
		assert.Equal(t, agents.CallSucceeded, call.Status)
		assert.Equal(t, map[string]any{"timedOut": true}, data)
		require.ErrorIs(t, f.awakeables.Resolve("event-1", nil, ""), repositories.ErrAwakeableNotFound, "too late to answer")
	})
	t.Run("is closed when the workflow is cancelled", func(t *testing.T) {
		f, _ := start(t, time.Hour)
		f.deliver(t, messaging.NewCancelWorkflowMessage(f.handler.workflow.ID(), "stop"))
		require.ErrorIs(t, f.awakeables.Resolve("event-1", nil, ""), repositories.ErrAwakeableNotFound)
	})
}

func childWait(schemaID string) agents.Wait {
	return agents.Wait{
		FunctionID: system.SubWorkflowFullFunctionID, Reference: "child-1",
		Input: []byte(`{"input":{"order":7,"note":"{{secret:KEY}}"}}`), Bound: []byte(`{"schemaId":"` + schemaID + `"}`),
	}
}

func TestAgentWait_SubWorkflow(t *testing.T) {
	f := startAgentFlow(t)
	w := f.ask(t, childWait(subwfChildSchemaID))
	f.stop(t)

	require.Len(t, f.triggered(), 1)
	assert.Equal(t, messaging.TriggerWorkflowMessage{
		SchemaID: subwfChildSchemaID, WorkflowID: "child-1", Environment: "staging",
		Input: map[string]any{"order": 7.0, "note": "{{secret:KEY}}"}, // the model cannot read secrets
	}, f.triggered()[0])
	ref, err := f.workflows.FindSubWorkflowRef("child-1")
	require.NoError(t, err)
	assert.Equal(t, w.ExecID, ref.ParentExecID)
	assert.Equal(t, firstChildCheck, f.process.timers[0].after)

	child := internalworkflow.New("child-1", subwfChildGraph(t), "staging")
	child.SetState(internalworkflow.StateRunning)
	require.NoError(t, f.workflows.Save(child))
	f.restart(t)
	assert.Empty(t, f.triggered(), "a child that runs is not started again")

	// It ended on another replica, so no message came: the next look finds it.
	child.SetState(internalworkflow.StateFinished)
	require.NoError(t, f.workflows.Save(child))
	f.deliver(t, f.process.timers[0].message)

	_, data := f.outcome(t, w)
	assert.Equal(t, "finished", data["status"])
	assert.Equal(t, 1, f.timesWoken())
	f.deliver(t, messaging.NewSubWorkflowCompletedMessage(f.handler.workflow.ID(), 0, w.ExecID, "child-1", "finished", nil))
	assert.Equal(t, 1, f.timesWoken(), "the late message changes nothing")
}

func TestAgentWait_SubWorkflowThatCannotRun(t *testing.T) {
	t.Run("ends with an error", func(t *testing.T) {
		f := startAgentFlow(t)
		w := f.ask(t, childWait(subwfChildSchemaID))
		f.stop(t)
		f.deliver(t, messaging.NewSubWorkflowCompletedMessage(f.handler.workflow.ID(), 0, w.ExecID, "child-1", "error", nil))
		call, _ := f.outcome(t, w)
		assert.Equal(t, agents.CallFailed, call.Status)
		assert.Equal(t, "workflow child-1 ended with state error", call.Error)
	})
	t.Run("does not exist", func(t *testing.T) {
		f := startAgentFlow(t)
		w := f.ask(t, childWait("nope"))
		f.stop(t)
		call, _ := f.outcome(t, w)
		assert.Equal(t, `workflow "nope" does not exist`, call.Error)
		assert.Empty(t, f.triggered())
	})
	t.Run("too deep", func(t *testing.T) {
		f := startAgentFlow(t)
		child := f.handler.workflow.ID()
		for i := range maxAgentDepth {
			parent := workflow.ID("parent-" + string(rune('a'+i)))
			require.NoError(t, f.workflows.SaveSubWorkflowRef(&internalworkflow.SubWorkflowRef{ParentWorkflowID: parent, ChildWorkflowID: child}))
			child = parent
		}
		root := internalworkflow.New(child, agentFlowGraph(t), "staging")
		require.NoError(t, f.workflows.Save(root))
		w := f.ask(t, childWait(subwfChildSchemaID))
		f.stop(t)
		call, _ := f.outcome(t, w)
		assert.Contains(t, call.Error, "levels deep")
		assert.Empty(t, f.triggered())
	})
}

func TestAgentWait_AWorkflowTheAgentWrote(t *testing.T) {
	start := func(t *testing.T) (*agentFlow, agents.Wait) {
		f := startAgentFlow(t)
		w := childWait(subwfChildSchemaID)
		w.FunctionID = system.AgentWorkflowFullFunctionID
		w = f.ask(t, w)
		f.stop(t)
		require.Len(t, f.triggered(), 1)
		assert.Equal(t, "staging", f.triggered()[0].Environment)
		return f, w
	}
	t.Run("ends well", func(t *testing.T) {
		f, w := start(t)
		f.deliver(t, messaging.NewSubWorkflowCompletedMessage(f.handler.workflow.ID(), 0, w.ExecID, "child-1", "finished", map[string]any{"c1": 1}))
		_, data := f.outcome(t, w)
		assert.Equal(t, map[string]any{"runId": "child-1", "status": "finished", "output": map[string]any{"c1": 1.0}}, data)
	})
	t.Run("a failed run is a result, with the reason", func(t *testing.T) {
		f, w := start(t)
		reason := "no such host"
		require.NoError(t, f.handler.traceRepo.Save(&internalworkflow.ExecutionTrace{WorkflowID: "child-1", Error: &reason}))
		f.deliver(t, messaging.NewSubWorkflowCompletedMessage(f.handler.workflow.ID(), 0, w.ExecID, "child-1", "error", nil))
		call, data := f.outcome(t, w)
		assert.Equal(t, agents.CallSucceeded, call.Status)
		assert.Equal(t, map[string]any{"runId": "child-1", "status": "error", "error": reason}, data)
	})
}

func askWait(schemaID string) agents.Wait {
	w := childWait(schemaID)
	w.FunctionID = system.AskAgentFullFunctionID
	return w
}

func TestAgentWait_AskAnotherAgent(t *testing.T) {
	t.Run("only the answer comes back", func(t *testing.T) {
		f := startAgentFlow(t)
		w := f.ask(t, askWait(subwfChildSchemaID))
		f.stop(t)
		require.Len(t, f.triggered(), 1)
		child := internalworkflow.New("child-1", subwfChildGraph(t), "staging")
		child.SetState(internalworkflow.StateFinished)
		require.NoError(t, f.workflows.Save(child))
		outputs := map[string]any{"c1": map[string]any{"internal": 1}, "c2": map[string]any{"price": 7}}
		f.deliver(t, messaging.NewSubWorkflowCompletedMessage(f.handler.workflow.ID(), 0, w.ExecID, "child-1", "finished", outputs))
		_, data := f.outcome(t, w)
		assert.Equal(t, map[string]any{"answer": map[string]any{"price": 7.0}}, data)
	})
	t.Run("an agent that waits for this one cannot be asked", func(t *testing.T) {
		f := startAgentFlow(t)
		parent := internalworkflow.New("parent", subwfChildGraph(t), "staging")
		require.NoError(t, f.workflows.Save(parent))
		require.NoError(t, f.workflows.SaveSubWorkflowRef(&internalworkflow.SubWorkflowRef{
			ParentWorkflowID: "parent", ChildWorkflowID: f.handler.workflow.ID(), ChildSchemaID: "ask-agent",
		}))
		w := f.ask(t, askWait(subwfChildSchemaID))
		f.stop(t)
		call, _ := f.outcome(t, w)
		assert.Contains(t, call.Error, "is waiting for your answer")
		assert.Empty(t, f.triggered())
	})
}

func lastStarted(f *agentFlow) messaging.ExecuteFunctionMessage {
	s := f.started()
	return s[len(s)-1]
}

func TestAgentWait_Function(t *testing.T) {
	f := startAgentFlow(t)
	w := f.ask(t, agents.Wait{
		FunctionID: slowFunction, Input: []byte(`{"file":"{{secret:KEY}}","key":"mine"}`), Bound: []byte(`{"key":"{{secret:KEY}}"}`),
	})
	f.stop(t)

	got := lastStarted(f)
	assert.Equal(t, w.ExecID, got.ExecID)
	assert.Equal(t, "{{secret:KEY}}", got.Input["file"], "the model cannot read secrets")
	bound, _ := got.Input["key"].(secrets.SecretValue)
	assert.Equal(t, "s3cr3t", bound.Reveal(), "a bound input wins")
	f.result(t, w.ExecID, workflow.NewFunctionResultAsync())
	stored, err := f.agents.FindWait(t.Context(), f.handler.workflow.ID(), w.ExecID)
	require.NoError(t, err)
	assert.Equal(t, agents.WaitAccepted, stored.State)

	f.deliver(t, messaging.NewAsyncFunctionResultMessage(f.handler.workflow.ID(), w.ExecID,
		workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": "no such file"})))

	call, _ := f.outcome(t, w)
	assert.Equal(t, agents.CallFailed, call.Status)
	assert.Equal(t, "no such file", call.Error)
	assert.Equal(t, f.agentExec, lastStarted(f).ExecID, "the agent reads the error")
}

func TestAgentWait_FunctionCutOffByARestart(t *testing.T) {
	for _, restartable := range []bool{true, false} {
		f := startAgentFlow(t)
		w := f.ask(t, agents.Wait{FunctionID: slowFunction, Restartable: restartable})
		f.stop(t)

		f.restart(t)

		call, _ := f.outcome(t, w)
		if restartable {
			assert.Equal(t, agents.CallRunning, call.Status)
			assert.Equal(t, w.ExecID, lastStarted(f).ExecID)
			continue
		}
		assert.Equal(t, agents.CallUnknown, call.Status)
		assert.Equal(t, agents.OutcomeUnknown, call.Error)
		require.Len(t, f.started(), 1)
		assert.Equal(t, f.agentExec, f.started()[0].ExecID, "only the agent runs again")
	}
}

func TestAgentWait_Approval(t *testing.T) {
	f := startAgentFlow(t)
	w := f.ask(t, agents.Wait{FunctionID: approval.RequestFullFunctionID, Restartable: true, Bound: []byte(`{"approvers":["ana@example.com"]}`)})
	f.stop(t)
	assert.Equal(t, "continue", lastStarted(f).Input["onReject"])
	now := time.Now()
	_, err := f.approvals.Create(&approval.Approval{
		ID: "a-1", WorkflowID: f.handler.workflow.ID(), ExecID: w.ExecID, Title: "Pay",
		Status: approval.StatusPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Recipients: []approval.Recipient{{Channel: approval.ChannelEmail, Address: "ana@example.com"}},
	})
	require.NoError(t, err)
	f.result(t, w.ExecID, workflow.NewFunctionResultAsync())
	require.Equal(t, internalworkflow.StateSleeping, f.handler.workflow.State())
	require.Len(t, f.process.timers, 1)

	f.restart(t)
	assert.Empty(t, f.started(), "people are not asked again")
	require.Len(t, f.process.timers, 1, "the deadline is set again")
	ok, err := f.approvals.Decide("a-1", 0, approval.StatusRejected, "too expensive", now)
	require.NoError(t, err)
	require.True(t, ok)
	f.deliver(t, f.process.timers[0].message) // the answer itself was lost: the deadline finds it

	call, data := f.outcome(t, w)
	assert.Equal(t, agents.CallSucceeded, call.Status)
	assert.Equal(t, false, data["approved"])
	assert.Equal(t, "too expensive", data["comment"])
	assert.Equal(t, 1, f.timesWoken())
}

// savedWorkflows holds the workflow an agent wrote, and fails as often as asked.
type savedWorkflows struct {
	ai.WorkflowStore
	schema   []byte
	failures int
	comments []string
}

func (s *savedWorkflows) Find(string) ([]byte, error)                        { return s.schema, nil }
func (s *savedWorkflows) Check(string, []byte) ([]ai.WorkflowProblem, error) { return nil, nil }
func (s *savedWorkflows) Save(_ string, schema []byte, comment string) error {
	if s.failures > 0 {
		s.failures--
		return errors.New("the database is away")
	}
	s.schema, s.comments = schema, append(s.comments, comment)
	return nil
}

func TestAgentWait_TurnOnAWorkflow(t *testing.T) {
	const written = `{"id":"agent-1-a","name":"a","nodes":[],"edges":[],"timeout":{},"metadata":{"agentDigest":"DIGEST"}}`
	digest := sha256.Sum256([]byte(`{"edges":[],"id":"agent-1-a","metadata":{},"name":"a","nodes":[],"timeout":{}}`))
	sum := hex.EncodeToString(digest[:])
	ask := func(t *testing.T) (*agentFlow, *savedWorkflows, agents.Wait) {
		f := startAgentFlow(t)
		store := &savedWorkflows{schema: []byte(strings.Replace(written, "DIGEST", sum, 1))}
		f.handler.agentWorkflows = store
		w := f.ask(t, agents.Wait{
			FunctionID: system.TurnOnWorkflowFullFunctionID, Restartable: true, Bound: []byte(`{"approvers":["ana@example.com"]}`),
			Input: []byte(`{"title":"Turn on a","turnOn":{"schemaId":"agent-1-a","digest":"` + sum +
				`","trigger":{"type":"cron","cron":{"expression":"0 8 * * *","timezone":"UTC","environment":"staging","overlap":"skip"}}}}`),
		})
		f.stop(t)
		started := lastStarted(f)
		assert.Equal(t, approval.RequestFullFunctionID, started.FunctionID, "it is asked as an approval")
		assert.Equal(t, "continue", started.Input["onReject"])
		return f, store, w
	}
	create := func(t *testing.T, f *agentFlow, w agents.Wait) {
		now := time.Now()
		_, err := f.approvals.Create(&approval.Approval{
			ID: "a-1", WorkflowID: f.handler.workflow.ID(), ExecID: w.ExecID, Title: "Turn on a",
			Status: approval.StatusPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			Recipients: []approval.Recipient{{Channel: approval.ChannelEmail, Address: "ana@example.com"}},
		})
		require.NoError(t, err)
		f.result(t, w.ExecID, workflow.NewFunctionResultAsync())
		require.Equal(t, internalworkflow.StateSleeping, f.handler.workflow.State())
	}
	approved := workflow.NewFunctionSuccessOutput(map[string]any{"approved": true})
	answer := func(t *testing.T, f *agentFlow, w agents.Wait) {
		f.deliver(t, messaging.NewAsyncFunctionResultMessage(f.handler.workflow.ID(), w.ExecID, approved))
	}

	t.Run("approved, with the store away at first", func(t *testing.T) {
		f, store, w := ask(t)
		create(t, f, w)
		ok, err := f.approvals.Decide("a-1", 0, approval.StatusApproved, "go", time.Now())
		require.NoError(t, err)
		require.True(t, ok)
		store.failures = 1
		answer(t, f, w)
		assert.Equal(t, 1, f.timesWoken(), "the agent waits until it is on")
		f.deliver(t, f.process.timers[len(f.process.timers)-1].message)

		_, data := f.outcome(t, w)
		assert.Equal(t, map[string]any{"turnedOn": true, "decision": "approved", "comment": "go"}, data)
		assert.Contains(t, string(store.schema), `"expression":"0 8 * * *"`)
		assert.Equal(t, []string{"Turned on by the approval a-1"}, store.comments)
		assert.Equal(t, 2, f.timesWoken())
	})
	t.Run("a message without a stored answer turns nothing on", func(t *testing.T) {
		f, store, w := ask(t)
		create(t, f, w)
		answer(t, f, w)
		call, _ := f.outcome(t, w)
		assert.Equal(t, agents.CallFailed, call.Status)
		assert.Empty(t, store.comments)
	})
	t.Run("nobody could be asked", func(t *testing.T) {
		f, store, w := ask(t)
		f.result(t, w.ExecID, workflow.FunctionResult{Output: failedOutput("PUBLIC_URL is not set")})
		call, _ := f.outcome(t, w)
		assert.Equal(t, "PUBLIC_URL is not set", call.Error)
		assert.Empty(t, store.comments)
	})
}
