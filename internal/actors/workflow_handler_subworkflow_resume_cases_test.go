package actors

import (
	"context"
	"testing"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/tracing"

	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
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
	entries, err := journalRepo.LoadAll(parent.ID().String())
	require.NoError(t, err)
	resumed := internalworkflow.New(parent.ID(), parentGraphWithTail(t), "default")
	resumed.Journal().LoadFrom(entries)
	handler, process := subwfNewHandler(resumed, workflowRepo, journalRepo)
	provider, err := tracing.NewProvider(&config.Config{})
	require.NoError(t, err)
	handler.tracingProvider = provider
	handler.spanCtx = context.Background()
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
		}
	}
}

func TestWorkflowHandler_ResumeSubWorkflow_FinishedChildDeliversResult(t *testing.T) {
	// Arrange: the child finished while the parent was down, so its notice was lost.
	workflowRepo := repositories.NewMemoryWorkflowRepository()
	journalRepo := repositories.NewMemoryJournalRepository()
	parent, subAction, childID := parkOnSubWorkflow(t, workflowRepo, journalRepo)
	child := internalworkflow.New(childID, subwfChildGraph(t), "default")
	child.SetState(internalworkflow.StateFinished)
	require.NoError(t, workflowRepo.Save(child))

	// Act
	resumed, process := resumeParent(t, parent, workflowRepo, journalRepo)

	// Assert
	assert.Equal(t, 0, countChildTriggers(process))
	completed := false
	for _, entry := range resumed.Journal().Entries() {
		if entry.Type == internalworkflow.JournalSubWorkflowCompleted && entry.ExecID == subAction.FunctionExecID.String() {
			completed = true
		}
	}
	assert.True(t, completed, "the parent must record the finished child's result")
	assert.Equal(t, internalworkflow.StateRunning, resumed.State(), "the parent must move past the sub-workflow step")
}
