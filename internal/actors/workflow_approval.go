package actors

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// approvalExpiryRetry is how long to wait before closing an approval again after a failure.
const approvalExpiryRetry = 30 * time.Second

// waitForApproval parks the workflow when execID is an approval request that was just sent
// (ADR-0046). The answer arrives as an async function result.
func (a *WorkflowHandler) waitForApproval(execID workflow.ExecID) {
	if a.approvalRepo == nil || !a.isFunction(execID, approval.RequestFullFunctionID) {
		return
	}
	ap, err := a.approvalRepo.FindByExec(a.workflow.ID().String(), execID.String())
	if err != nil {
		a.Log().Error("failed to load approval of exec %s: %s", execID, err)
		a.scheduleApprovalExpiry(execID, approvalExpiryRetry)
		return
	}
	a.workflow.SetState(internalworkflow.StateSleeping)
	a.persistWorkflowState()
	a.scheduleApprovalExpiry(execID, time.Until(ap.ExpiresAt))
}

// isFunction reports whether execID is a step that runs the function.
func (a *WorkflowHandler) isFunction(execID workflow.ExecID, functionID string) bool {
	entry, exists := a.workflow.AuditLog().Get(execID.String())
	if !exists {
		return false
	}
	node, err := a.workflow.Graph().FindNode(entry.FunctionNodeID)
	return err == nil && node.FunctionID() == functionID
}

// resumeApprovals continues, after a restart, the approvals the workflow was waiting on: one
// decided while the workflow was down is delivered, a pending one gets its deadline back.
func (a *WorkflowHandler) resumeApprovals() {
	if a.approvalRepo == nil {
		return
	}
	approvals, err := a.approvalRepo.FindByWorkflow(a.workflow.ID().String())
	if err != nil {
		a.Log().Error("failed to load approvals of workflow %s: %s", a.workflow.ID(), err)
		return
	}
	for _, ap := range approvals {
		if a.isTerminalState() {
			return
		}
		if !a.workflow.IsCurrentExec(ap.ExecID) {
			continue
		}
		if ap.Status == approval.StatusPending {
			a.scheduleApprovalExpiry(ap.ExecID, time.Until(ap.ExpiresAt))
			continue
		}
		a.deliverApproval(ap)
	}
}

func (a *WorkflowHandler) scheduleApprovalExpiry(execID workflow.ExecID, after time.Duration) {
	if _, err := a.SendAfter(a.PID(), messaging.NewApprovalExpiredMessage(execID), max(after, 0)); err != nil {
		a.Log().Error("failed to schedule approval expiry of exec %s: %s", execID, err)
	}
}

// handleMsgApprovalExpired closes an approval nobody answered in time. An answer that was stored
// but never reached the workflow is delivered instead.
func (a *WorkflowHandler) handleMsgApprovalExpired(msg messaging.Message) error {
	expired, ok := msg.Args.(messaging.ApprovalExpiredMessage)
	if !ok || a.isTerminalState() {
		return nil
	}
	w, handled := a.takeAgentWait(expired.ExecID, msg)
	if handled || (w == nil && !a.workflow.IsCurrentExec(expired.ExecID)) {
		return nil
	}
	ap, err := a.closeExpiredApproval(expired.ExecID)
	switch {
	case errors.Is(err, repositories.ErrApprovalNotFound):
		a.Log().Error("no approval found for exec %s", expired.ExecID)
	case err != nil:
		a.Log().Error("failed to close approval of exec %s: %s", expired.ExecID, err)
		a.scheduleApprovalExpiry(expired.ExecID, approvalExpiryRetry)
	case ap.Status == approval.StatusPending:
		a.scheduleApprovalExpiry(expired.ExecID, max(time.Until(ap.ExpiresAt), time.Second))
	default:
		a.deliverApproval(ap)
	}
	return nil
}

func (a *WorkflowHandler) closeExpiredApproval(execID workflow.ExecID) (*approval.Approval, error) {
	workflowID := a.workflow.ID().String()
	ap, err := a.approvalRepo.FindByExec(workflowID, execID.String())
	if err != nil || ap.Status != approval.StatusPending {
		return ap, err
	}
	if _, err := a.approvalRepo.Expire(ap.ID, time.Now()); err != nil {
		return nil, err
	}
	return a.approvalRepo.FindByExec(workflowID, execID.String())
}

func (a *WorkflowHandler) deliverApproval(ap *approval.Approval) {
	a.Log().Info("approval %s of workflow %s is %s", ap.ID, ap.WorkflowID, ap.Status)
	_ = a.handleMsgAsyncFunctionResult(messaging.NewAsyncFunctionResultMessage(ap.WorkflowID, ap.ExecID, ap.Output()))
}
