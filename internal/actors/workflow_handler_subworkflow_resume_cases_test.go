package actors

import (
	"context"
	"errors"
	"testing"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/tracing"

	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parentGraphWithTail is the parent graph of the restart test plus a node after the sub-workflow step, so the
// parent keeps running (instead of completing) once the child's result is delivered.
func parentGraphWithTail(t *testing.T) *internalworkflow.Graph {
	t.Helper()
	graph := subwfParentGraph(t)
	schema := graph.Schema()
	schema.Nodes = append(schema.Nodes, &internalworkflow.NodeSchema{ID: "n3", Function: "debug/nil"})
	schema.Edges = append(schema.Edges, &internalworkflow.EdgeSchema{ID: "e2", From: "n2", To: "n3"})
	tail, err := internalworkflow.NewGraph(&schema)
	require.NoError(t, err)
	n2, err := graph.FindNode("n2")
	require.NoError(t, err)
	require.NoError(t, tail.UpdateNodeMetadata("n2", n2.FunctionMetadata()))
	return tail
}

// parkOnSubWorkflow runs the parent graph of the restart test up to its synchronous sub-workflow step and
// returns the parent, its pending sub-workflow action and the child id that was started.
func parkOnSubWorkflow(
	t *testing.T,
	workflowRepo repositories.WorkflowRepository,
	journalRepo repositories.JournalRepository,
) (*internalworkflow.Workflow, *workflowactions.RunFunctionAction, workflow.ID) {
	t.Helper()
	wf := internalworkflow.New(workflow.NewID(), parentGraphWithTail(t), "default")
	require.NoError(t, workflowRepo.Save(wf))

	trigger, ok := wf.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	wf.SetResultFor(trigger.FunctionExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionSuccessOutput(map[string]any{}),
	})
	subAction, ok := wf.Next(trigger.ThreadID).(*workflowactions.RunFunctionAction)
	require.True(t, ok)

	handler, process := subwfNewHandler(wf, workflowRepo, journalRepo)
	handler.handleWorkflowAction(subAction)

	children, _ := subwfDistinctChildren(t, workflowRepo, journalRepo, wf.ID().String(),
		subAction.FunctionExecID.String(), process)
	require.Len(t, children, 1)
	return wf, subAction, workflow.ID(children[0])
}

func resumeParent(
	t *testing.T,
	parent *internalworkflow.Workflow,
	workflowRepo repositories.WorkflowRepository,
	journalRepo repositories.JournalRepository,
) (*internalworkflow.Workflow, *subwfProcess) {
	t.Helper()
	return resumeParentOn(t, parent, workflowRepo, journalRepo, newAnyGraphs())
}

func resumeParentOn(
	t *testing.T,
	parent *internalworkflow.Workflow,
	workflowRepo repositories.WorkflowRepository,
	journalRepo repositories.JournalRepository,
	graphs *anyGraphs,
) (*internalworkflow.Workflow, *subwfProcess) {
	t.Helper()
	entries, err := journalRepo.LoadAll(parent.ID().String())
	require.NoError(t, err)
	resumed := internalworkflow.New(parent.ID(), parentGraphWithTail(t), "default")
	resumed.Journal().LoadFrom(entries)
	handler, process := subwfNewHandler(resumed, workflowRepo, journalRepo)
	handler.graphService = graphs
	provider, err := tracing.NewProvider(&config.Config{})
	require.NoError(t, err)
	handler.tracingProvider = provider
	handler.fuseMetrics = metrics.NewFuseMetrics()
	handler.startRootSpan()
	handler.objectStore = objectstore.NewMemoryObjectStore()
	handler.traceRepo = repositories.NewMemoryTraceRepository()
	handler.eventBus = events.NewMemoryBus(t.Context())
	handler.handleWorkflowAction(resumed.Resume())
	return resumed, process
}

func countChildTriggers(process *subwfProcess) int {
	count := 0
	for _, sent := range process.sent {
		if msg, ok := sent.message.(messaging.Message); ok && msg.Type == messaging.TriggerWorkflow {
			count++
		}
	}
	return count
}

func TestWorkflowHandler_SubWorkflow_ChildReceivesInput(t *testing.T) {
	// Arrange
	workflowRepo := repositories.NewMemoryWorkflowRepository()
	journalRepo := repositories.NewMemoryJournalRepository()
	wf := internalworkflow.New(workflow.NewID(), subwfParentGraph(t), "default")
	require.NoError(t, workflowRepo.Save(wf))
	trigger, ok := wf.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	wf.SetResultFor(trigger.FunctionExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionSuccessOutput(map[string]any{}),
	})
	handler, process := subwfNewHandler(wf, workflowRepo, journalRepo)

	// Act
	handler.handleWorkflowAction(wf.Next(trigger.ThreadID))

	// Assert
	require.Equal(t, 1, countChildTriggers(process))
	for _, sent := range process.sent {
		if msg, isMsg := sent.message.(messaging.Message); isMsg && msg.Type == messaging.TriggerWorkflow {
			child, isTrigger := msg.Args.(messaging.TriggerWorkflowMessage)
			require.True(t, isTrigger)
			assert.Equal(t, map[string]any{"section": "a"}, child.Input)
		}
	}
}

func TestWorkflowHandler_ResumeSubWorkflow_RunningChildKeepsParentAsleep(t *testing.T) {
	// Arrange
	workflowRepo := repositories.NewMemoryWorkflowRepository()
	journalRepo := repositories.NewMemoryJournalRepository()
	parent, _, childID := parkOnSubWorkflow(t, workflowRepo, journalRepo)
	child := internalworkflow.New(childID, subwfChildGraph(t), "default")
	child.SetState(internalworkflow.StateRunning)
	require.NoError(t, workflowRepo.Save(child))

	// Act
	resumed, process := resumeParent(t, parent, workflowRepo, journalRepo)

	// Assert
	assert.Equal(t, 0, countChildTriggers(process), "a running child must not be triggered again")
	assert.Equal(t, internalworkflow.StateSleeping, resumed.State())
}

func TestWorkflowHandler_ResumeSubWorkflow_UnstartedChildIsTriggeredWithSameID(t *testing.T) {
	// Arrange: the parent journalled the child but the child never saved itself.
	workflowRepo := repositories.NewMemoryWorkflowRepository()
	journalRepo := repositories.NewMemoryJournalRepository()
	parent, _, childID := parkOnSubWorkflow(t, workflowRepo, journalRepo)

	// Act
	_, process := resumeParent(t, parent, workflowRepo, journalRepo)

	// Assert
	require.Equal(t, 1, countChildTriggers(process))
	for _, sent := range process.sent {
		if msg, ok := sent.message.(messaging.Message); ok && msg.Type == messaging.TriggerWorkflow {
			trigger, isTrigger := msg.Args.(messaging.TriggerWorkflowMessage)
			require.True(t, isTrigger)
			assert.Equal(t, childID, trigger.WorkflowID)
			assert.Equal(t, map[string]any{"section": "a"}, trigger.Input)
		}
	}
}

func TestWorkflowHandler_ResumeSubWorkflow_FinishedChildDeliversResult(t *testing.T) {
	// Arrange: the child finished while the parent was down, so its notice was lost.
	workflowRepo := repositories.NewMemoryWorkflowRepository()
	journalRepo := repositories.NewMemoryJournalRepository()
	parent, subAction, childID := parkOnSubWorkflow(t, workflowRepo, journalRepo)
	child := internalworkflow.New(childID, subwfChildGraph(t), "default")
	childTrigger, ok := child.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	child.SetResultFor(childTrigger.FunctionExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionSuccessOutput(map[string]any{"answer": 42}),
	})
	child.SetState(internalworkflow.StateFinished)
	require.NoError(t, workflowRepo.Save(child))

	// Act
	resumed, process := resumeParent(t, parent, workflowRepo, journalRepo)

	// Assert
	assert.Equal(t, 0, countChildTriggers(process))
	assert.Equal(t, 1, countSubWorkflowCompleted(resumed, subAction.FunctionExecID), "the parent must record the finished child's result")
	assert.Equal(t, internalworkflow.StateRunning, resumed.State(), "the parent must move past the sub-workflow step")
	stepOutput, ok := resumed.AggregatedOutputSnapshot()["n2"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"c1": map[string]any{"answer": 42}}, stepOutput["output"],
		"the parent must receive the finished child's output")
}

func TestWorkflowHandler_SubWorkflowCompleted_IgnoresStepWithResult(t *testing.T) {
	// Arrange: a reattach delivered the finished child's result, then its live notice arrives.
	workflowRepo := repositories.NewMemoryWorkflowRepository()
	journalRepo := repositories.NewMemoryJournalRepository()
	parent, subAction, childID := parkOnSubWorkflow(t, workflowRepo, journalRepo)
	child := internalworkflow.New(childID, subwfChildGraph(t), "default")
	child.SetState(internalworkflow.StateFinished)
	require.NoError(t, workflowRepo.Save(child))
	resumed, _ := resumeParent(t, parent, workflowRepo, journalRepo)
	handler, _ := subwfNewHandler(resumed, workflowRepo, journalRepo)

	// Act
	err := handler.handleMsgSubWorkflowCompleted(messaging.NewSubWorkflowCompletedMessage(
		parent.ID(), subAction.ThreadID, subAction.FunctionExecID, childID,
		internalworkflow.StateFinished.String(), map[string]any{"late": true},
	))

	// Assert
	require.NoError(t, err)
	assert.Equal(t, 1, countSubWorkflowCompleted(resumed, subAction.FunctionExecID))
}

func countSubWorkflowCompleted(wf *internalworkflow.Workflow, execID workflow.ExecID) int {
	count := 0
	for _, entry := range wf.Journal().Entries() {
		if entry.Type == internalworkflow.JournalSubWorkflowCompleted && entry.ExecID == execID.String() {
			count++
		}
	}
	return count
}

// asyncParentGraphWithTail is parentGraphWithTail with the sub-workflow step marked async.
func asyncParentGraphWithTail(t *testing.T) *internalworkflow.Graph {
	t.Helper()
	base := parentGraphWithTail(t)
	schema := base.Schema()
	edges := make([]*internalworkflow.EdgeSchema, 0, len(schema.Edges))
	for _, edge := range schema.Edges {
		copied := *edge
		if copied.ID == "e1" {
			copied.Input = append(append([]internalworkflow.InputMapping{}, edge.Input...),
				internalworkflow.InputMapping{Source: internalworkflow.SourceSchema, Value: true, MapTo: "async"})
		}
		edges = append(edges, &copied)
	}
	schema.Edges = edges
	graph, err := internalworkflow.NewGraph(&schema)
	require.NoError(t, err)
	require.NoError(t, graph.UpdateNodeMetadata("n2", &packages.FunctionMetadata{
		Input: packages.FunctionInputMetadata{
			Parameters: map[string]workflow.ParameterSchema{
				"schemaId": {Name: "schemaId", Type: "string", Required: true},
				"async":    {Name: "async", Type: "bool"},
			},
		},
	}))
	return graph
}

// crashAfterAsyncChildJournalled runs the async parent up to its sub-workflow step and persists the
// `subworkflow:started` entry, modelling a crash before the step's "triggered" result was saved.
func crashAfterAsyncChildJournalled(
	t *testing.T,
	workflowRepo repositories.WorkflowRepository,
	journalRepo repositories.JournalRepository,
) (*internalworkflow.Workflow, *workflowactions.RunFunctionAction, workflow.ID) {
	t.Helper()
	wf := internalworkflow.New(workflow.NewID(), asyncParentGraphWithTail(t), "default")
	require.NoError(t, workflowRepo.Save(wf))
	trigger, ok := wf.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	wf.SetResultFor(trigger.FunctionExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionSuccessOutput(map[string]any{}),
	})
	subAction, ok := wf.Next(trigger.ThreadID).(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	require.Equal(t, true, subAction.Args["async"])

	childID := workflow.NewID()
	wf.Journal().Append(internalworkflow.JournalEntry{
		Type:     internalworkflow.JournalSubWorkflowStarted,
		ThreadID: subAction.ThreadID,
		ExecID:   subAction.FunctionExecID.String(),
		Data: map[string]any{
			"childWorkflowId": childID.String(),
			"childSchemaId":   subwfChildSchemaID,
			"async":           true,
		},
	})
	handler, _ := subwfNewHandler(wf, workflowRepo, journalRepo)
	handler.persistJournal()
	return wf, subAction, childID
}

func TestWorkflowHandler_ResumeSubWorkflow_AsyncStepMovesOn(t *testing.T) {
	tests := []struct {
		name          string
		childSaved    bool
		wantTriggered int
	}{
		{name: "running child is not triggered again", childSaved: true, wantTriggered: 0},
		{name: "unsaved child is triggered again", childSaved: false, wantTriggered: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			workflowRepo := repositories.NewMemoryWorkflowRepository()
			journalRepo := repositories.NewMemoryJournalRepository()
			parent, subAction, childID := crashAfterAsyncChildJournalled(t, workflowRepo, journalRepo)
			if tt.childSaved {
				child := internalworkflow.New(childID, subwfChildGraph(t), "default")
				child.SetState(internalworkflow.StateRunning)
				require.NoError(t, workflowRepo.Save(child))
			}
			entries, err := journalRepo.LoadAll(parent.ID().String())
			require.NoError(t, err)
			resumed := internalworkflow.New(parent.ID(), asyncParentGraphWithTail(t), "default")
			resumed.Journal().LoadFrom(entries)
			handler, process := subwfNewHandler(resumed, workflowRepo, journalRepo)
			provider, err := tracing.NewProvider(&config.Config{})
			require.NoError(t, err)
			handler.tracingProvider = provider
			handler.spanCtx = context.Background()

			// Act
			handler.handleWorkflowAction(resumed.Resume())

			// Assert
			assert.Equal(t, tt.wantTriggered, countChildTriggers(process))
			entry, found := resumed.AuditLog().Get(subAction.FunctionExecID.String())
			require.True(t, found)
			require.NotNil(t, entry.Result, "the async step must record its triggered result")
			assert.Equal(t, "triggered", entry.Result.Output.Data["status"])
			assert.Equal(t, childID.String(), entry.Result.Output.Data["workflowId"])
			startedTail := false
			for _, e := range resumed.Journal().Entries() {
				if e.Type == internalworkflow.JournalStepStarted && e.FunctionNodeID == "n3" {
					startedTail = true
				}
			}
			assert.True(t, startedTail, "the parent must move past the async sub-workflow step")
		})
	}
}

// failingGetRepository fails Get for one workflow id, modelling a transient database error.
type failingGetRepository struct {
	repositories.WorkflowRepository
	failID string
}

func (r *failingGetRepository) Get(id string) (*internalworkflow.Workflow, error) {
	if id == r.failID {
		return nil, errors.New("connection reset")
	}
	return r.WorkflowRepository.Get(id)
}

func TestWorkflowHandler_ResumeSubWorkflow_ReadErrorDoesNotRetriggerChild(t *testing.T) {
	// Arrange
	memoryRepo := repositories.NewMemoryWorkflowRepository()
	journalRepo := repositories.NewMemoryJournalRepository()
	parent, _, childID := parkOnSubWorkflow(t, memoryRepo, journalRepo)
	workflowRepo := &failingGetRepository{WorkflowRepository: memoryRepo, failID: childID.String()}

	entries, err := journalRepo.LoadAll(parent.ID().String())
	require.NoError(t, err)
	resumed := internalworkflow.New(parent.ID(), parentGraphWithTail(t), "default")
	resumed.Journal().LoadFrom(entries)
	handler, process := subwfNewHandler(resumed, workflowRepo, journalRepo)
	provider, err := tracing.NewProvider(&config.Config{})
	require.NoError(t, err)
	handler.tracingProvider = provider
	handler.fuseMetrics = metrics.NewFuseMetrics()
	handler.startRootSpan()
	handler.objectStore = objectstore.NewMemoryObjectStore()
	handler.traceRepo = repositories.NewMemoryTraceRepository()
	bus := events.NewMemoryBus(context.Background())
	t.Cleanup(func() { _ = bus.Close() })
	handler.eventBus = bus

	// Act
	handler.handleWorkflowAction(resumed.Resume())

	// Assert
	assert.Equal(t, 0, countChildTriggers(process), "a read error must not start the child again")
	assert.Equal(t, internalworkflow.StateError, resumed.State())
}
