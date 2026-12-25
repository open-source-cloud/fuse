package actors

import (
	"context"
	"time"

	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Undoing the finished steps of a workflow that fails or is cancelled (ADR-0095). The workflow stays
// in its state, with its claim and its slot, until the last step is undone, and ends then. Every step
// is in the journal before its function runs, so another process can go on.

// undoWaitLimit is how long to wait for a step that still ran when the workflow failed. After it nobody
// knows whether the step did its work.
const undoWaitLimit = 5 * time.Minute

// retryUndoMsg starts the next try to undo a step.
type retryUndoMsg struct {
	execID workflow.ExecID
}

func (a *WorkflowHandler) rememberRetry(execID workflow.ExecID, cancel gen.CancelFunc) {
	if a.retries == nil {
		a.retries = make(map[string]gen.CancelFunc)
	}
	a.retries[execID.String()] = cancel
}

// callOffRetries stops the next tries that did not begin yet and returns their steps.
func (a *WorkflowHandler) callOffRetries() []string {
	var calledOff []string
	for execID, cancel := range a.retries {
		if cancel != nil && cancel() {
			calledOff = append(calledOff, execID)
		}
	}
	a.retries = nil
	return calledOff
}

// withdrawWorkerTasks takes back the steps that wait for a worker and returns them. They did nothing,
// and a worker must not start one while the others are undone.
func (a *WorkflowHandler) withdrawWorkerTasks() []string {
	execIDs, err := a.workerTasks.Withdraw(context.Background(), a.workflow.ID())
	if err != nil {
		a.Log().Error("failed to withdraw the worker tasks of workflow %s: %s", a.workflow.ID(), err)
	}
	withdrawn := make([]string, len(execIDs))
	for i, execID := range execIDs {
		withdrawn[i] = execID.String()
	}
	return withdrawn
}

// startUndo undoes the steps of a workflow that is about to end in outcome. It returns false when there
// is nothing to undo and the workflow can end now.
func (a *WorkflowHandler) startUndo(outcome internalworkflow.State, nodeID, reason string) bool {
	if a.isTerminalState() || a.workflow.Undoing() || !a.workflow.HasUndo() {
		return false
	}
	if !a.workflow.BeginUndo(outcome, nodeID, reason, append(a.callOffRetries(), a.withdrawWorkerTasks()...)) {
		return false
	}
	a.executionTimer.CancelAll()
	a.cancelWaits()
	a.persistWorkflowState()
	a.Log().Info("workflow %s will end in state %s: undoing %d steps first", a.workflow.ID(), outcome, a.workflow.StepsLeftToUndo())

	if outcome == internalworkflow.StateCancelled {
		a.cancelChildren(false)
	}
	for _, wait := range a.workflow.UndoWaits() {
		a.waitBeforeUndo(wait)
		childID, found := a.journaledSubWorkflowChild(wait.ExecID)
		if found && outcome != internalworkflow.StateCancelled {
			a.cancelChild(childID, false)
		}
	}
	a.continueUndo()
	return true
}

// waitBeforeUndo limits the wait for a step that still runs. A sub-workflow has no limit: it was
// cancelled, and ends when its own steps are undone.
func (a *WorkflowHandler) waitBeforeUndo(wait internalworkflow.UndoWait) {
	if wait.SubWorkflow {
		return
	}
	limit := undoWaitLimit
	if wait.Timeout > 0 {
		limit = min(limit, wait.Timeout)
	}
	a.executionTimer.Start(a, a.PID(), wait.ExecID.String(), limit)
}

// resumeUndo goes on with an undoing that a restart cut off.
func (a *WorkflowHandler) resumeUndo() {
	a.Log().Info("workflow %s goes on undoing its steps: %d left", a.workflow.ID(), a.workflow.StepsLeftToUndo())
	a.persistWorkflowState()
	for _, wait := range a.workflow.UndoWaits() {
		if !wait.SubWorkflow {
			a.waitBeforeUndo(wait)
			continue
		}
		childID, found := a.journaledSubWorkflowChild(wait.ExecID)
		if !found { // the restart came before the sub-workflow
			a.workflow.GiveUpUndoWait(wait.ExecID)
			continue
		}
		a.cancelChild(childID, false)
		a.checkChildBeforeUndo(wait.ExecID, childID)
	}
	if attempt, waiting := a.workflow.CurrentUndo(); attempt != nil {
		if waiting {
			a.startUndoTimeout(attempt)
			return
		}
		a.runUndo(attempt)
		return
	}
	a.continueUndo()
}

// checkChildBeforeUndo takes the result of a sub-workflow that ended while its parent was down.
func (a *WorkflowHandler) checkChildBeforeUndo(execID workflow.ExecID, childID workflow.ID) {
	child, err := a.workflowRepository.Get(childID.String())
	if err != nil || child == nil {
		a.Log().Error("failed to load sub-workflow %s: %v", childID, err)
		a.workflow.GiveUpUndoWait(execID)
		return
	}
	if !isFinalWorkflowState(child.State()) {
		return
	}
	msg := messaging.SubWorkflowCompletedMessage{
		ParentWorkflowID: a.workflow.ID(),
		ParentThreadID:   execID.Thread(),
		ParentExecID:     execID,
		ChildWorkflowID:  childID,
		ChildFinalState:  child.State().String(),
		ChildOutput:      child.AggregatedOutputSnapshot(),
	}
	a.workflow.EndUndoWait(execID, subWorkflowResult(msg))
	a.journalSubWorkflowEnd(msg)
}

// continueUndo undoes the next step, or ends the workflow when none is left.
func (a *WorkflowHandler) continueUndo() {
	if waits := a.workflow.UndoWaits(); len(waits) > 0 {
		a.persistJournal()
		a.Log().Info("workflow %s waits for %d running steps before it undoes the others", a.workflow.ID(), len(waits))
		return
	}
	attempt := a.workflow.NextUndo()
	a.persistJournal()
	if attempt == nil {
		a.finishUndo()
		return
	}
	a.runUndo(attempt)
}

func (a *WorkflowHandler) runUndo(attempt *internalworkflow.UndoAttempt) {
	a.Log().Info("undoing step %s (exec %s) of workflow %s", attempt.NodeID, attempt.StepExecID, a.workflow.ID())
	if attempt.InputError != "" {
		a.failUndo(attempt.FunctionExecID, attempt.InputError)
		return
	}
	a.startUndoTimeout(attempt)
	if attempt.FunctionID == system.SubWorkflowFullFunctionID {
		schemaID, _ := attempt.Args["schemaId"].(string)
		input, _ := attempt.Args["input"].(map[string]any)
		a.handleSubWorkflowAction(&workflowactions.RunSubWorkflowAction{
			ParentWorkflowID: a.workflow.ID(),
			ParentThreadID:   attempt.ThreadID,
			ParentExecID:     attempt.FunctionExecID,
			SchemaID:         schemaID,
			Input:            input,
		})
		return
	}
	pool := WorkflowFuncPoolName(a.workflow.ID())
	if err := a.Send(pool, a.executeFunctionMessage(attempt.RunFunctionAction)); err != nil {
		a.Log().Error("failed to send the undo of step %s to %s: %s", attempt.NodeID, pool, err)
		a.failUndo(attempt.FunctionExecID, "the function could not be started")
	}
}

func (a *WorkflowHandler) startUndoTimeout(attempt *internalworkflow.UndoAttempt) {
	if attempt.Timeout > 0 {
		a.executionTimer.Start(a, a.PID(), attempt.FunctionExecID.String(), attempt.Timeout)
	}
}

// failUndo reports that the function that undoes a step could not run. It goes through the mailbox, so
// many failures in a row do not pile up on the stack. It does nothing for a step.
func (a *WorkflowHandler) failUndo(execID workflow.ExecID, reason string) {
	if !a.workflow.Undoing() {
		return
	}
	result := workflow.FunctionResult{Output: workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": reason})}
	if err := a.Send(a.PID(), messaging.NewFunctionResultMessage(a.workflow.ID(), execID.Thread(), execID, result)); err != nil {
		a.Log().Error("failed to report the failed undo %s: %s", execID, err)
	}
}

// handleMsgWhileUndoing handles the messages of a workflow that undoes its steps. Only the results it
// waits for count: no other step may go on.
func (a *WorkflowHandler) handleMsgWhileUndoing(msg messaging.Message) {
	switch args := msg.Args.(type) {
	case messaging.FunctionResultMessage:
		a.handleUndoResult(args.ExecID, &args.Result)
	case messaging.AsyncFunctionResultMessage:
		if args.Output.Status == workflow.FunctionWaiting {
			return
		}
		if a.isOfEarlierTry(args) {
			a.Log().Warning("ignoring late result for exec %s of workflow %s", args.ExecID, a.workflow.ID())
			return
		}
		a.handleUndoResult(args.ExecID, &workflow.FunctionResult{Async: true, Output: args.Output})
	case messaging.SubWorkflowCompletedMessage:
		// A child that an earlier try started counts no more.
		if childID, _ := a.journaledSubWorkflowChild(args.ParentExecID); childID != args.ChildWorkflowID {
			return
		}
		a.journalSubWorkflowEnd(args)
		a.handleUndoResult(args.ParentExecID, subWorkflowResult(args))
	case messaging.TimeoutMessage:
		a.handleUndoTimeout(workflow.ExecID(args.ExecID))
	case messaging.CancelWorkflowMessage:
		if !args.SkipUndo {
			a.Log().Info("workflow %s is already ending: it undoes its steps first", a.workflow.ID())
			return
		}
		a.stopUndo()
	default:
		a.Log().Debug("ignoring %s: workflow %s undoes its steps", msg.Type, a.workflow.ID())
	}
}

func (a *WorkflowHandler) handleUndoResult(execID workflow.ExecID, result *workflow.FunctionResult) {
	if a.workflow.EndUndoWait(execID, result) {
		if !result.IsAccepted() {
			a.executionTimer.Cancel(execID.String())
		}
		a.continueUndo()
		return
	}
	progress, ok := a.workflow.SetUndoResult(execID, result)
	if !ok {
		a.Log().Warning("ignoring result for exec %s: workflow %s undoes its steps", execID, a.workflow.ID())
		if result.Async && a.workflow.IsWorkerStep(execID) {
			a.dropWorkerTasks(execID) // nobody waited for it any more when it was stored for the workers
		}
		return
	}
	a.persistJournal()
	switch {
	case progress.Retry:
		a.executionTimer.Cancel(execID.String())
		a.Log().Warning("undoing step %s of workflow %s failed, trying again in %s", progress.NodeID, a.workflow.ID(), progress.RetryIn)
		if _, err := a.SendAfter(a.PID(), retryUndoMsg{execID: execID}, progress.RetryIn); err != nil {
			a.Log().Error("failed to schedule the next try: %s", err)
			a.retryUndo(retryUndoMsg{execID: execID})
		}
		return
	case progress.Status == internalworkflow.UndoRunning:
		return // the result comes later
	case progress.Status == internalworkflow.UndoFailed:
		a.Log().Error("step %s of workflow %s could not be undone", progress.NodeID, a.workflow.ID())
	default:
		a.Log().Info("step %s of workflow %s undone", progress.NodeID, a.workflow.ID())
	}
	a.executionTimer.Cancel(execID.String())
	a.continueUndo()
}

func (a *WorkflowHandler) retryUndo(msg retryUndoMsg) {
	if a.workflow == nil {
		return
	}
	if attempt, _ := a.workflow.CurrentUndo(); attempt != nil && attempt.FunctionExecID == msg.execID {
		a.runUndo(attempt)
	}
}

func (a *WorkflowHandler) handleUndoTimeout(execID workflow.ExecID) {
	if !a.executionTimer.Expire(execID.String()) {
		return
	}
	if a.workflow.IsWorkerStep(execID) {
		a.dropWorkerTasks(execID)
	}
	if a.workflow.GiveUpUndoWait(execID) {
		a.Log().Warning("stopped waiting for exec %s of workflow %s before undoing its steps", execID, a.workflow.ID())
		a.continueUndo()
		return
	}
	a.handleUndoResult(execID, &workflow.FunctionResult{
		Output: workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": "execution timeout exceeded"}),
	})
}

// stopUndo ends the workflow at once, because someone asked to leave the other steps as they are.
func (a *WorkflowHandler) stopUndo() {
	a.workflow.StopUndo()
	a.cancelChildren(true)
	a.finishUndo()
}

func (a *WorkflowHandler) finishUndo() {
	a.executionTimer.CancelAll()
	nodeID, reason, counts := a.workflow.EndUndo()
	a.failedNode, a.failReason = nodeID, reason
	a.persistJournal()
	if counts.Failed+counts.Unknown+counts.Stopped > 0 {
		a.Log().Warning("workflow %s undid %d steps, but %d failed to undo, %d may have done their work and %d were left out",
			a.workflow.ID(), counts.Undone, counts.Failed, counts.Unknown, counts.Stopped)
	} else {
		a.Log().Info("workflow %s undid %d steps", a.workflow.ID(), counts.Undone)
	}
	a.sendWorkflowCompleted()
}
