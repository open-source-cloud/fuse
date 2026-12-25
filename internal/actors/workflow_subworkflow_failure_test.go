package actors

import (
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/tracing"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// childFlow is a workflow whose first step starts a sub-workflow and waits for it.
type childFlow struct {
	graph     *internalworkflow.Graph
	workflows repositories.WorkflowRepository
	journal   repositories.JournalRepository
	handler   *WorkflowHandler
	process   *waitProcess
	step      *workflowactions.RunFunctionAction
}

func startChildFlow(t *testing.T, retry *internalworkflow.RetryPolicy, errorEdge bool) *childFlow {
	t.Helper()
	schema := &internalworkflow.GraphSchema{
		ID: "child-flow", Name: "child flow",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "child", Function: system.SubWorkflowFullFunctionID, Retry: retry},
			{ID: "after", Function: "debug/nil"},
		},
		Edges: []*internalworkflow.EdgeSchema{{ID: "ok", From: "child", To: "after"}},
	}
	if errorEdge {
		schema.Nodes = append(schema.Nodes, &internalworkflow.NodeSchema{ID: "rescue", Function: "debug/nil"})
		schema.Edges = append(schema.Edges, &internalworkflow.EdgeSchema{ID: "failed", From: "child", To: "rescue", OnError: true})
	}
	graph, err := internalworkflow.NewGraph(schema)
	require.NoError(t, err)
	f := &childFlow{
		graph: graph, workflows: repositories.NewMemoryWorkflowRepository(), journal: repositories.NewMemoryJournalRepository(),
	}
	wf := internalworkflow.New(workflow.NewID(), graph, "default")
	require.NoError(t, f.workflows.Save(wf))
	f.load(t, wf)
	f.step = wf.Trigger().(*workflowactions.RunFunctionAction)
	f.handler.handleWorkflowAction(f.step)
	return f
}

func (f *childFlow) load(t *testing.T, wf *internalworkflow.Workflow) {
	t.Helper()
	provider, err := tracing.NewProvider(&config.Config{})
	require.NoError(t, err)
	f.handler, _ = subwfNewHandler(wf, f.workflows, f.journal)
	f.process = &waitProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	f.handler.Process = f.process
	f.handler.executionTimer = NewExecutionTimer()
	f.handler.tracingProvider = provider
	f.handler.traceRepo = repositories.NewMemoryTraceRepository()
	f.handler.eventBus = events.NewMemoryBus(t.Context())
	f.handler.fuseMetrics = metrics.NewFuseMetrics()
	f.handler.startRootSpan()
}

// restart loads the workflow from its stored journal, as another replica does.
func (f *childFlow) restart(t *testing.T) {
	t.Helper()
	entries, err := f.journal.LoadAll(f.handler.workflow.ID().String())
	require.NoError(t, err)
	resumed := internalworkflow.New(f.handler.workflow.ID(), f.graph, "default")
	resumed.Journal().LoadFrom(entries)
	f.load(t, resumed)
	f.handler.handleWorkflowAction(resumed.Resume())
}

// child returns the sub-workflow started last.
func (f *childFlow) child(t *testing.T) workflow.ID {
	t.Helper()
	id, found := f.handler.journaledSubWorkflowChild(f.step.FunctionExecID)
	require.True(t, found, "no sub-workflow waits")
	return id
}

func (f *childFlow) end(t *testing.T, child workflow.ID, state internalworkflow.State) {
	t.Helper()
	require.NoError(t, f.handler.HandleMessage(gen.PID{}, messaging.NewSubWorkflowCompletedMessage(
		f.handler.workflow.ID(), f.step.ThreadID, f.step.FunctionExecID, child, state.String(), map[string]any{"partial": 1})))
}

// started returns the steps that the workflow began, by node.
func (f *childFlow) started() []string {
	var nodes []string
	for _, entry := range f.handler.workflow.Journal().Entries() {
		if entry.Type == internalworkflow.JournalStepStarted {
			nodes = append(nodes, entry.FunctionNodeID)
		}
	}
	return nodes
}

func retryOnce() *internalworkflow.RetryPolicy {
	return &internalworkflow.RetryPolicy{MaxAttempts: 1, Backoff: internalworkflow.BackoffConfig{
		Type: internalworkflow.BackoffFixed, InitialInterval: internalworkflow.FlexibleDuration(time.Minute),
	}}
}

// The workflow went on as if its sub-workflow had worked, and ended as finished.
func TestSubWorkflow_thatDoesNotFinish_failsItsStep(t *testing.T) {
	for _, state := range []internalworkflow.State{internalworkflow.StateError, internalworkflow.StateCancelled} {
		t.Run(state.String(), func(t *testing.T) {
			f := startChildFlow(t, nil, false)
			child := f.child(t)

			f.end(t, child, state)

			assert.Equal(t, internalworkflow.StateError, f.handler.workflow.State())
			assert.Equal(t, []string{"child"}, f.started(), "the next step does not run")
			nodeID, result := f.handler.workflow.LastFailure()
			assert.Equal(t, "child", nodeID)
			assert.Equal(t, map[string]any{
				"workflowId": child.String(), "status": state.String(), "output": map[string]any{"partial": 1},
				"error": "sub-workflow " + child.String() + " ended in state " + state.String(),
			}, result.Output.Data)
		})
	}
}

func TestSubWorkflow_thatFinishes_leadsToTheNextStep(t *testing.T) {
	f := startChildFlow(t, retryOnce(), true)

	f.end(t, f.child(t), internalworkflow.StateFinished)

	assert.Equal(t, []string{"child", "after"}, f.started())
}

func TestSubWorkflow_thatFails_followsTheErrorEdge(t *testing.T) {
	f := startChildFlow(t, nil, true)

	f.end(t, f.child(t), internalworkflow.StateError)

	assert.Equal(t, []string{"child", "rescue"}, f.started())
	assert.Equal(t, internalworkflow.StateRunning, f.handler.workflow.State())
}

func TestSubWorkflow_thatCannotStart_followsTheErrorEdge(t *testing.T) {
	f := startChildFlow(t, nil, true)

	f.handler.failSubWorkflowStep(&workflowactions.RunSubWorkflowAction{
		ParentThreadID: f.step.ThreadID, ParentExecID: f.step.FunctionExecID,
	}, "child", errTooManyWaiting)

	assert.Equal(t, []string{"child", "rescue"}, f.started())
}

func TestSubWorkflow_thatFails_startsANewOneForEachTry(t *testing.T) {
	f := startChildFlow(t, retryOnce(), false)
	first := f.child(t)

	f.end(t, first, internalworkflow.StateError)
	require.Len(t, f.process.timers, 1)
	assert.Equal(t, time.Minute, f.process.timers[0].after)
	require.NoError(t, f.handler.HandleMessage(gen.PID{}, f.process.timers[0].message))

	second := f.child(t)
	assert.NotEqual(t, first, second)
	f.end(t, first, internalworkflow.StateFinished)
	assert.Equal(t, []string{"child"}, f.started(), "the first one does not count any more")
	f.end(t, second, internalworkflow.StateFinished)
	assert.Equal(t, []string{"child", "after"}, f.started())
}

func TestSubWorkflow_thatFailsAtEachTry_failsTheWorkflow(t *testing.T) {
	f := startChildFlow(t, retryOnce(), false)
	f.end(t, f.child(t), internalworkflow.StateError)
	require.NoError(t, f.handler.HandleMessage(gen.PID{}, f.process.timers[0].message))

	f.end(t, f.child(t), internalworkflow.StateError)

	assert.Equal(t, internalworkflow.StateError, f.handler.workflow.State())
	assert.Len(t, f.process.timers, 1)
}

// A replica that stops while a step waits for its next try left the workflow open for ever.
func TestSubWorkflow_restartedBeforeItsNextTry_goesOn(t *testing.T) {
	f := startChildFlow(t, retryOnce(), false)
	first := f.child(t)
	f.end(t, first, internalworkflow.StateError)

	f.restart(t)

	second := f.child(t)
	assert.NotEqual(t, first, second)
	f.end(t, second, internalworkflow.StateError)
	assert.Equal(t, internalworkflow.StateError, f.handler.workflow.State(), "the try before the restart counts")
}

func TestSubWorkflow_thatFailsWhileItsWorkflowIsRestarted_failsItsStep(t *testing.T) {
	f := startChildFlow(t, nil, true)
	child := internalworkflow.New(f.child(t), subwfChildGraph(t), "default")
	child.SetState(internalworkflow.StateError)
	require.NoError(t, f.workflows.Save(child))

	f.restart(t)

	assert.Equal(t, []string{"child", "rescue"}, f.started())
}

// startLoopOfChildren runs a loop of two items whose body is one step that starts a sub-workflow. With
// errorEdge, that step leads to rescue when it fails.
func startLoopOfChildren(t *testing.T, errorEdge bool) (*waitFixture, *WorkflowHandler, *waitProcess) {
	t.Helper()
	f := newWaitFixture(t)
	f.graph = withoutWork(t, foreachGraph(t, system.SubWorkflowFullFunctionID, map[string]any{"schemaId": "child"}))
	if errorEdge {
		schema := f.graph.Schema()
		schema.Nodes = append(schema.Nodes, &internalworkflow.NodeSchema{ID: "rescue", Function: "debug/rescue"})
		schema.Edges = append(schema.Edges, &internalworkflow.EdgeSchema{ID: "failed", From: "last", To: "rescue", OnError: true})
		withEdge, err := internalworkflow.NewGraph(&schema)
		require.NoError(t, err)
		for _, id := range []string{"loop", "last"} {
			node, err := f.graph.FindNode(id)
			require.NoError(t, err)
			require.NoError(t, withEdge.UpdateNodeMetadata(id, node.FunctionMetadata()))
		}
		f.graph = withEdge
	}
	handler, process := f.newHandler(t)
	action := handler.workflow.Trigger().(*workflowactions.RunFunctionAction)
	action.Args = map[string]any{"items": []any{"a", "b"}}
	handler.handleWorkflowAction(action)
	return f, handler, process
}

// endLastChild ends the sub-workflow started last.
func endLastChild(t *testing.T, f *waitFixture, h *WorkflowHandler, state internalworkflow.State) {
	t.Helper()
	var started *internalworkflow.JournalEntry
	for _, entry := range h.workflow.Journal().Entries() {
		if entry.Type == internalworkflow.JournalSubWorkflowStarted {
			started = &entry
		}
	}
	require.NotNil(t, started)
	require.NoError(t, h.handleMsgSubWorkflowCompleted(messaging.NewSubWorkflowCompletedMessage(
		f.workflowID, started.ThreadID, workflow.ExecID(started.ExecID), workflow.ID(started.Data["childWorkflowId"].(string)), state.String(), nil)))
}

func TestSubWorkflow_thatFailsInALoop_followsTheErrorEdgeOfItsIteration(t *testing.T) {
	f, handler, process := startLoopOfChildren(t, true)
	succeed := func(i int, function string) {
		run := process.functions()[i]
		require.Equal(t, function, run.FunctionID)
		require.NoError(t, handler.handleMsgFunctionResult(messaging.NewFunctionResultMessage(
			f.workflowID, run.ThreadID, run.ExecID, workflow.NewFunctionResultSuccess())))
	}

	process.startIterations(t, handler)
	endLastChild(t, f, handler, internalworkflow.StateError)
	require.Len(t, process.functions(), 1)
	succeed(0, "debug/rescue")
	process.startIterations(t, handler) // the item after the one that failed
	endLastChild(t, f, handler, internalworkflow.StateFinished)
	require.Len(t, process.functions(), 2, "an item that works does not take the error edge")
	succeed(1, "debug/end")

	assert.Equal(t, internalworkflow.StateFinished, handler.workflow.State())
}

func TestSubWorkflow_thatFailsInALoop_withoutAnErrorEdge_failsTheWorkflow(t *testing.T) {
	f, handler, process := startLoopOfChildren(t, false)
	process.startIterations(t, handler)

	endLastChild(t, f, handler, internalworkflow.StateError)

	assert.Equal(t, internalworkflow.StateError, handler.workflow.State())
	assert.Empty(t, process.functions(), "neither the next item nor the step after the loop runs")
}
