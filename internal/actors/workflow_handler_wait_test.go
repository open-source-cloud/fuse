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
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitTimer is a timeout the handler scheduled.
type waitTimer struct {
	message   any
	after     time.Duration
	cancelled bool
}

// waitProcess records scheduled messages instead of delivering them.
type waitProcess struct {
	subwfProcess
	timers []*waitTimer
}

func (p *waitProcess) PID() gen.PID    { return gen.PID{} }
func (p *waitProcess) Parent() gen.PID { return gen.PID{} }

func (p *waitProcess) SendAfter(_ any, message any, after time.Duration) (gen.CancelFunc, error) {
	timer := &waitTimer{message: message, after: after}
	p.timers = append(p.timers, timer)
	return func() bool {
		timer.cancelled = true
		return true
	}, nil
}

// waitFixture is one workflow, parked on a system/wait step, with the stores that survive a restart.
type waitFixture struct {
	graph         *internalworkflow.Graph
	workflowID    workflow.ID
	workflowRepo  repositories.WorkflowRepository
	journalRepo   repositories.JournalRepository
	awakeableRepo repositories.AwakeableRepository
}

func newWaitFixture(t *testing.T) *waitFixture {
	t.Helper()
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID:   "wait-schema",
		Name: "wait schema",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "wait", Function: system.WaitFullFunctionID},
			{ID: "after", Function: "debug/nil"},
		},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "wait", To: "after"}},
	})
	require.NoError(t, err)
	return &waitFixture{
		graph:         graph,
		workflowID:    workflow.NewID(),
		workflowRepo:  repositories.NewMemoryWorkflowRepository(),
		journalRepo:   repositories.NewMemoryJournalRepository(),
		awakeableRepo: repositories.NewMemoryAwakeableRepository(),
	}
}

func (f *waitFixture) newHandler(t *testing.T) (*WorkflowHandler, *waitProcess) {
	t.Helper()
	wf := internalworkflow.New(f.workflowID, f.graph, "default")
	handler, _ := subwfNewHandler(wf, f.workflowRepo, f.journalRepo)
	process := &waitProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	provider, err := tracing.NewProvider(&config.Config{})
	require.NoError(t, err)
	handler.Process = process
	handler.awakeableRepo = f.awakeableRepo
	handler.traceRepo = repositories.NewMemoryTraceRepository()
	handler.objectStore = objectstore.NewMemoryObjectStore()
	handler.eventBus = events.NewMemoryBus(t.Context())
	handler.fuseMetrics = metrics.NewFuseMetrics()
	handler.tracingProvider = provider
	handler.executionTimer = NewExecutionTimer()
	handler.waits = make(map[string]string)
	handler.startRootSpan()
	return handler, process
}

// start runs a new workflow up to its wait step.
func (f *waitFixture) start(t *testing.T, timeout string) (*WorkflowHandler, *waitProcess, *workflowactions.RunFunctionAction) {
	t.Helper()
	handler, process := f.newHandler(t)
	action, ok := handler.workflow.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	action.Args = map[string]any{"timeout": timeout}
	handler.handleWorkflowAction(action)
	return handler, process, action
}

// restart runs the workflow from its stored journal, as Init does after a restart.
func (f *waitFixture) restart(t *testing.T) (*WorkflowHandler, *waitProcess) {
	t.Helper()
	handler, process := f.newHandler(t)
	entries, err := f.journalRepo.LoadAll(f.workflowID.String())
	require.NoError(t, err)
	handler.workflow.Journal().LoadFrom(entries)
	handler.handleWorkflowAction(handler.workflow.Resume())
	return handler, process
}

func (f *waitFixture) onlyPending(t *testing.T) *internalworkflow.Awakeable {
	t.Helper()
	pending, err := f.awakeableRepo.FindPending(f.workflowID.String())
	require.NoError(t, err)
	require.Len(t, pending, 1)
	return pending[0]
}

func (f *waitFixture) statusOf(t *testing.T, id string) internalworkflow.AwakeableStatus {
	t.Helper()
	awakeable, err := f.awakeableRepo.FindByID(id)
	require.NoError(t, err)
	return awakeable.Status
}

func resolvedMessage(a *internalworkflow.Awakeable, data map[string]any) messaging.Message {
	return messaging.NewAwakeableResolvedMessage(a.WorkflowID, a.ID, a.ExecID, a.ThreadID, data)
}

func TestWorkflowHandler_Wait_ResolvedStepIgnoresItsTimeout(t *testing.T) {
	// Arrange
	fixture := newWaitFixture(t)
	handler, process, action := fixture.start(t, "1h")
	awakeable := fixture.onlyPending(t)
	require.Len(t, process.timers, 1)
	require.NoError(t, fixture.awakeableRepo.Resolve(awakeable.ID, map[string]any{"approved": true}))

	// Act: the timeout message was already in the mailbox when the answer arrived.
	require.NoError(t, handler.handleMsgAwakeableResolved(resolvedMessage(awakeable, map[string]any{"approved": true})))
	err := handler.handleMsgTimeout(messaging.NewTimeoutMessage(action.FunctionExecID.String()))

	// Assert
	require.NoError(t, err)
	assert.True(t, process.timers[0].cancelled, "the timeout must be cancelled")
	assert.Equal(t, internalworkflow.StateRunning, handler.workflow.State(), "a late timeout must not fail the answered step")
}

func TestWorkflowHandler_Wait_AnswerThatBeatsTheTimeoutWins(t *testing.T) {
	// Arrange: the answer is stored, its message has not arrived yet.
	fixture := newWaitFixture(t)
	handler, _, action := fixture.start(t, "1h")
	awakeable := fixture.onlyPending(t)
	require.NoError(t, fixture.awakeableRepo.Resolve(awakeable.ID, map[string]any{"approved": true}))

	// Act
	require.NoError(t, handler.handleMsgTimeout(messaging.NewTimeoutMessage(action.FunctionExecID.String())))

	// Assert
	assert.Equal(t, internalworkflow.StateSleeping, handler.workflow.State())
	require.NoError(t, handler.handleMsgAwakeableResolved(resolvedMessage(awakeable, nil)))
	assert.Equal(t, internalworkflow.StateRunning, handler.workflow.State())
}

func TestWorkflowHandler_Wait_TimeoutClosesTheAwakeable(t *testing.T) {
	// Arrange
	fixture := newWaitFixture(t)
	handler, _, action := fixture.start(t, "1h")
	awakeable := fixture.onlyPending(t)

	// Act
	err := handler.handleMsgTimeout(messaging.NewTimeoutMessage(action.FunctionExecID.String()))

	// Assert
	require.NoError(t, err)
	assert.Equal(t, internalworkflow.StateError, handler.workflow.State())
	assert.Equal(t, internalworkflow.AwakeableTimedOut, fixture.statusOf(t, awakeable.ID))
}

func TestWorkflowHandler_Wait_CancelClosesTheAwakeable(t *testing.T) {
	// Arrange
	fixture := newWaitFixture(t)
	handler, _, _ := fixture.start(t, "")
	awakeable := fixture.onlyPending(t)

	// Act
	err := handler.handleMsgCancelWorkflow(messaging.NewCancelWorkflowMessage(fixture.workflowID, "test"))

	// Assert
	require.NoError(t, err)
	assert.Equal(t, internalworkflow.AwakeableCancelled, fixture.statusOf(t, awakeable.ID))
}

func TestWorkflowHandler_Wait_RestartKeepsIDAndDeadline(t *testing.T) {
	// Arrange
	fixture := newWaitFixture(t)
	fixture.start(t, "1h")
	before := fixture.onlyPending(t)
	before.DeadlineAt = time.Now().Add(10 * time.Minute)
	require.NoError(t, fixture.awakeableRepo.Save(before))

	// Act
	handler, process := fixture.restart(t)

	// Assert
	assert.Equal(t, before.ID, fixture.onlyPending(t).ID)
	assert.Equal(t, internalworkflow.StateSleeping, handler.workflow.State())
	require.Len(t, process.timers, 1)
	assert.InDelta(t, 10*time.Minute, process.timers[0].after, float64(time.Minute), "only the remaining time counts")
}

func TestWorkflowHandler_Wait_RestartWithoutTimeoutWaitsForever(t *testing.T) {
	fixture := newWaitFixture(t)
	fixture.start(t, "")
	assert.True(t, fixture.onlyPending(t).DeadlineAt.IsZero())

	_, process := fixture.restart(t)

	assert.Empty(t, process.timers)
	fixture.onlyPending(t)
}

func TestWorkflowHandler_Wait_RestartDeliversAnswerGivenWhileDown(t *testing.T) {
	// Arrange
	fixture := newWaitFixture(t)
	fixture.start(t, "1h")
	awakeable := fixture.onlyPending(t)
	require.NoError(t, fixture.awakeableRepo.Resolve(awakeable.ID, map[string]any{"approved": true}))

	// Act: the restart delivers the answer, then the stored signal arrives as well.
	handler, _ := fixture.restart(t)
	require.NoError(t, handler.handleMsgAwakeableResolved(resolvedMessage(awakeable, nil)))

	// Assert
	assert.Equal(t, internalworkflow.StateRunning, handler.workflow.State())
	output, ok := handler.workflow.AggregatedOutputSnapshot()["wait"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"approved": true}, output["data"])
	pending, err := fixture.awakeableRepo.FindPending(fixture.workflowID.String())
	require.NoError(t, err)
	assert.Empty(t, pending, "no second awakeable")
}
