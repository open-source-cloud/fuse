package actors

import (
	"context"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/tracing"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// approvalProcess is subwfProcess plus the timers the approval code sets.
type approvalProcess struct {
	subwfProcess
	timers []time.Duration
}

func (p *approvalProcess) PID() gen.PID { return gen.PID{} }
func (p *approvalProcess) SendAfter(_ any, _ any, after time.Duration) (gen.CancelFunc, error) {
	p.timers = append(p.timers, after)
	return func() bool { return true }, nil
}

// approvalRun is a workflow start -> ask -> pay, with an error edge ask -> refuse, whose approval
// request was just sent.
type approvalRun struct {
	workflows repositories.WorkflowRepository
	journal   repositories.JournalRepository
	approvals *repositories.MemoryApprovalRepository
	handler   *WorkflowHandler
	process   *approvalProcess
	execID    workflow.ExecID
}

func approvalGraph(t *testing.T) *internalworkflow.Graph {
	t.Helper()
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: "pay", Name: "pay",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "start", Function: "fuse/pkg/debug/nil"},
			{ID: "ask", Function: approval.RequestFullFunctionID},
			{ID: "pay", Function: "fuse/pkg/debug/nil"},
			{ID: "refuse", Function: "fuse/pkg/debug/nil"},
		},
		Edges: []*internalworkflow.EdgeSchema{
			{ID: "e1", From: "start", To: "ask"},
			{ID: "e2", From: "ask", To: "pay"},
			{ID: "e3", From: "ask", To: "refuse", OnError: true},
		},
	})
	require.NoError(t, err)
	return graph
}

func (r *approvalRun) load(t *testing.T, wf *internalworkflow.Workflow) {
	t.Helper()
	provider, err := tracing.NewProvider(&config.Config{})
	require.NoError(t, err)
	h, _ := subwfNewHandler(wf, r.workflows, r.journal)
	r.process = &approvalProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	h.Process = r.process
	h.approvalRepo = r.approvals
	h.executionTimer = NewExecutionTimer()
	h.tracingProvider = provider
	h.objectStore = objectstore.NewMemoryObjectStore()
	h.traceRepo = repositories.NewMemoryTraceRepository()
	h.eventBus = events.NewMemoryBus(context.Background())
	h.fuseMetrics = metrics.NewFuseMetrics()
	h.spanCtx = context.Background()
	r.handler = h
	h.startRootSpan()
}

func startApproval(t *testing.T) *approvalRun {
	t.Helper()
	r := &approvalRun{
		workflows: repositories.NewMemoryWorkflowRepository(),
		journal:   repositories.NewMemoryJournalRepository(),
		approvals: repositories.NewMemoryApprovalRepository(),
	}
	wf := internalworkflow.New(workflow.NewID(), approvalGraph(t), "default")
	require.NoError(t, r.workflows.Save(wf))
	r.load(t, wf)

	start := wf.Trigger().(*workflowactions.RunFunctionAction)
	r.result(t, start.FunctionExecID, workflow.NewFunctionResultSuccess())
	r.execID = currentExecOf(t, wf, "ask")
	now := time.Now()
	_, err := r.approvals.Create(&approval.Approval{
		ID: "a-1", WorkflowID: wf.ID(), ExecID: r.execID, Title: "Pay", FailOnReject: true,
		Status: approval.StatusPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Recipients: []approval.Recipient{{Channel: approval.ChannelEmail, Address: "ana@example.com"}},
	})
	require.NoError(t, err)
	r.result(t, r.execID, workflow.NewFunctionResultAsync())
	return r
}

func (r *approvalRun) result(t *testing.T, execID workflow.ExecID, result workflow.FunctionResult) {
	t.Helper()
	require.NoError(t, r.handler.handleMsgFunctionResult(
		messaging.NewFunctionResultMessage(r.handler.workflow.ID(), execID.Thread(), execID, result)))
}

// restart rebuilds the workflow from its journal, as a new process does.
func (r *approvalRun) restart(t *testing.T) {
	t.Helper()
	old := r.handler.workflow
	entries, err := r.journal.LoadAll(old.ID().String())
	require.NoError(t, err)
	wf := internalworkflow.New(old.ID(), approvalGraph(t), "default")
	wf.Journal().LoadFrom(entries)
	r.load(t, wf)
	r.handler.handleWorkflowAction(wf.Resume())
	r.handler.resumeApprovals()
}

func (r *approvalRun) decide(t *testing.T, status approval.Status) *approval.Approval {
	t.Helper()
	ok, err := r.approvals.Decide("a-1", 0, status, "", time.Now())
	require.NoError(t, err)
	require.True(t, ok)
	a, err := r.approvals.FindByExec(r.handler.workflow.ID().String(), r.execID.String())
	require.NoError(t, err)
	return a
}

// timesStarted counts how often a node was started, over the whole life of the workflow.
func (r *approvalRun) timesStarted(nodeID string) int {
	count := 0
	for _, e := range r.handler.workflow.Journal().Entries() {
		if e.Type == internalworkflow.JournalStepStarted && e.FunctionNodeID == nodeID {
			count++
		}
	}
	return count
}

func currentExecOf(t *testing.T, wf *internalworkflow.Workflow, nodeID string) workflow.ExecID {
	t.Helper()
	for _, e := range wf.Journal().Entries() {
		if e.Type == internalworkflow.JournalStepStarted && e.FunctionNodeID == nodeID {
			return workflow.ExecID(e.ExecID)
		}
	}
	t.Fatalf("node %s was not started", nodeID)
	return ""
}

func TestApproval_WorkflowSleepsUntilTheDeadline(t *testing.T) {
	r := startApproval(t)

	assert.Equal(t, internalworkflow.StateSleeping, r.handler.workflow.State())
	require.Len(t, r.process.timers, 1)
	assert.InDelta(t, time.Hour, r.process.timers[0], float64(time.Minute))
	assert.Zero(t, r.timesStarted("pay"))
}

func TestApproval_AnswerContinuesOnceEvenWhenRepeated(t *testing.T) {
	r := startApproval(t)
	a := r.decide(t, approval.StatusApproved)

	r.handler.deliverApproval(a)
	r.handler.deliverApproval(a)

	assert.Equal(t, 1, r.timesStarted("pay"))
	assert.Zero(t, r.timesStarted("refuse"))
	assert.Equal(t, internalworkflow.StateRunning, r.handler.workflow.State())
}

func TestApproval_RejectionTakesTheErrorEdge(t *testing.T) {
	r := startApproval(t)

	r.handler.deliverApproval(r.decide(t, approval.StatusRejected))

	assert.Zero(t, r.timesStarted("pay"))
	assert.Equal(t, 1, r.timesStarted("refuse"))
}

func TestApproval_AnswerBeforeTheRequestReturns(t *testing.T) {
	// The first person answers while the node still sends to the others.
	r := startApproval(t)
	r.handler.deliverApproval(r.decide(t, approval.StatusApproved))

	r.result(t, r.execID, workflow.NewFunctionResultAsync())

	assert.Equal(t, 1, r.timesStarted("pay"))
	assert.Equal(t, internalworkflow.StateRunning, r.handler.workflow.State())
	assert.Equal(t, true, r.handler.workflow.AggregatedOutputSnapshot()["ask"].(map[string]any)["approved"])
}

func TestApproval_RestartKeepsWaitingAndThenContinues(t *testing.T) {
	r := startApproval(t)

	r.restart(t)

	assert.Equal(t, 1, r.timesStarted("ask"), "people are not asked again")
	require.Len(t, r.process.timers, 1, "the deadline is set again")
	r.handler.deliverApproval(r.decide(t, approval.StatusApproved))
	assert.Equal(t, 1, r.timesStarted("pay"))
}

func TestApproval_AnswerWhileDownIsDeliveredOnRestart(t *testing.T) {
	r := startApproval(t)
	r.decide(t, approval.StatusApproved)

	r.restart(t)

	assert.Equal(t, 1, r.timesStarted("pay"))
}

func TestApproval_Expiry(t *testing.T) {
	expire := func(t *testing.T, r *approvalRun) {
		t.Helper()
		require.NoError(t, r.handler.handleMsgApprovalExpired(messaging.NewApprovalExpiredMessage(r.execID)))
	}

	t.Run("before the deadline it waits again", func(t *testing.T) {
		r := startApproval(t)
		expire(t, r)
		assert.Len(t, r.process.timers, 2)
		assert.Equal(t, internalworkflow.StateSleeping, r.handler.workflow.State())
	})
	t.Run("an undelivered answer is used", func(t *testing.T) {
		r := startApproval(t)
		r.decide(t, approval.StatusApproved)
		expire(t, r)
		assert.Equal(t, 1, r.timesStarted("pay"))
	})
	t.Run("nobody answered", func(t *testing.T) {
		r := startApproval(t)
		_, err := r.approvals.Expire("a-1", time.Now().Add(2*time.Hour))
		require.NoError(t, err)
		expire(t, r)
		assert.Equal(t, 1, r.timesStarted("refuse"))
	})
}
