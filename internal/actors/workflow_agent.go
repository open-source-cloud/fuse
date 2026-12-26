package actors

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Slow tool calls of an agent (ADR-0071). The agent stops, this file runs the calls it asked for, and
// the agent starts again, with the same execution id, when all of them have an outcome. After a restart
// the agent's node runs again, finds its calls open and parks, which picks every call up again.

const (
	// agentStoreRetry is the pause before trying again after the store failed.
	agentStoreRetry = 10 * time.Second
	// The end of a sub-workflow is announced only on the replica it ran on, so the parent also
	// looks, less and less often.
	firstChildCheck = 30 * time.Second
	lastChildCheck  = 10 * time.Minute
	// maxAgentDepth bounds how deep agents may start workflows that start workflows.
	maxAgentDepth = 8
)

// dropOpenTurns closes the conversation turns of an ended workflow that got no answer: its agent
// failed or the workflow was cancelled.
func (a *WorkflowHandler) dropOpenTurns() {
	if a.agentRepo == nil {
		return
	}
	if schema := a.workflow.Graph().Schema(); !schema.HasAgents() {
		return
	}
	if err := a.agentRepo.DropTurns(context.Background(), a.workflow.ID(), time.Now()); err != nil {
		a.Log().Error("failed to close the conversation turns of workflow %s: %s", a.workflow.ID(), err)
	}
}

// parkAgent runs after an agent stopped to wait for its slow tools.
func (a *WorkflowHandler) parkAgent(execID workflow.ExecID) {
	waits, err := a.agentRepo.Waits(context.Background(), agents.RunKey{WorkflowID: a.workflow.ID(), ExecID: execID})
	if err != nil {
		a.Log().Error("failed to load the waits of agent %s: %s", execID, err)
		a.sendLater(messaging.NewAsyncFunctionResultMessage(a.workflow.ID(), execID, workflow.NewFunctionOutput(workflow.FunctionWaiting, nil)))
		return
	}
	if len(waits) == 0 {
		a.wakeAgent(execID)
		return
	}
	a.parkedAgents[execID] = struct{}{}
	a.workflow.SetState(internalworkflow.StateSleeping)
	for i := range waits {
		if _, attached := a.agentWaits[waits[i].ExecID]; !attached {
			a.agentWaits[waits[i].ExecID] = struct{}{}
			a.runWait(&waits[i], firstChildCheck)
		}
	}
	a.persistWorkflowState()
}

// wakeAgent starts the agent again so it reads the outcomes.
func (a *WorkflowHandler) wakeAgent(execID workflow.ExecID) {
	delete(a.parkedAgents, execID)
	entry, exists := a.workflow.AuditLog().Get(execID.String())
	if !exists {
		return
	}
	node, err := a.workflow.Graph().FindNode(entry.FunctionNodeID)
	if err != nil {
		a.Log().Error("failed to find the node of agent %s: %s", execID, err)
		return
	}
	a.handleWorkflowRunFunctionAction(&workflowactions.RunFunctionAction{
		ThreadID: entry.ThreadID, FunctionID: node.FunctionID(), FunctionExecID: execID, Args: entry.Input,
	})
	a.persistWorkflowState()
}

// takeAgentWait returns the open slow call that execID belongs to. With handled set the message needs
// nothing more: it came too late, or the store failed and it is delivered again later.
func (a *WorkflowHandler) takeAgentWait(execID workflow.ExecID, msg messaging.Message) (w *agents.Wait, handled bool) {
	if a.agentRepo == nil {
		return nil, false
	}
	if _, isStep := a.workflow.AuditLog().Get(execID.String()); isStep {
		return nil, false
	}
	if a.isTerminalState() {
		return nil, true
	}
	w, err := a.agentRepo.FindWait(context.Background(), a.workflow.ID(), execID)
	if errors.Is(err, agents.ErrWaitNotFound) {
		a.Log().Debug("ignoring message for exec %s: no agent waits for it", execID)
		return nil, true
	}
	if err != nil {
		a.Log().Error("failed to load agent wait %s: %s", execID, err)
		a.sendLater(msg)
		return nil, true
	}
	return w, false
}

func (a *WorkflowHandler) sendLater(msg messaging.Message) {
	if _, err := a.SendAfter(a.PID(), msg, agentStoreRetry); err != nil {
		a.Log().Error("failed to schedule %s: %s", msg.Type, err)
	}
}

func (a *WorkflowHandler) lookLater(execID workflow.ExecID, after, every time.Duration) {
	if _, err := a.SendAfter(a.PID(), messaging.NewAgentWaitDueMessage(execID, every), max(after, 0)); err != nil {
		a.Log().Error("failed to schedule the check of agent wait %s: %s", execID, err)
	}
}

func (a *WorkflowHandler) handleMsgAgentWaitDue(msg messaging.Message) error {
	due, ok := msg.Args.(messaging.AgentWaitDueMessage)
	if !ok {
		return nil
	}
	if w, handled := a.takeAgentWait(due.ExecID, msg); !handled && w != nil {
		a.runWait(w, due.Every)
	}
	return nil
}

// runWait starts a slow call, or picks it up where an earlier process left it.
func (a *WorkflowHandler) runWait(w *agents.Wait, every time.Duration) {
	switch w.FunctionID {
	case system.SleepFullFunctionID:
		if left := time.Until(*w.WakeAt); left > 0 {
			a.lookLater(w.ExecID, left, 0)
			return
		}
		a.finishWait(w, workflow.NewFunctionSuccessOutput(map[string]any{"slept": true}))
	case system.WaitFullFunctionID:
		a.runEventWait(w)
	case system.SubWorkflowFullFunctionID, system.AskAgentFullFunctionID, system.AgentWorkflowFullFunctionID:
		a.runChildWait(w, every)
	default:
		a.runFunctionWait(w)
	}
}

// finishWait stores the outcome of a slow call and starts the agent again when it was the last one.
func (a *WorkflowHandler) finishWait(w *agents.Wait, output workflow.FunctionOutput) {
	if w.FunctionID == system.TurnOnWorkflowFullFunctionID {
		var err error
		if output, err = a.turnOnWorkflow(w, output); err != nil {
			a.Log().Error("failed to carry out the answer to agent wait %s: %s", w.ExecID, err)
			a.lookLater(w.ExecID, agentStoreRetry, 0)
			return
		}
	}
	now := time.Now()
	call := w.Call
	call.FinishedAt = &now
	if output.Status == workflow.FunctionSuccess {
		result, err := json.Marshal(output.Data)
		if err != nil {
			output = failedOutput(fmt.Sprintf("encode result: %s", err))
		}
		call.Status, call.Result = agents.CallSucceeded, result
	}
	if output.Status != workflow.FunctionSuccess {
		text, _ := output.Data["error"].(string)
		call.Status, call.Result, call.Error = agents.CallFailed, nil, cmp.Or(text, "the call failed")
		if call.Error == agents.OutcomeUnknown {
			call.Status = agents.CallUnknown
		}
	}
	err := a.agentRepo.FinishCall(context.Background(), call)
	if err != nil && !errors.Is(err, agents.ErrConflict) {
		a.Log().Error("failed to save the outcome of agent wait %s: %s", w.ExecID, err)
		a.sendLater(messaging.NewAsyncFunctionResultMessage(a.workflow.ID(), w.ExecID, output))
		return
	}
	delete(a.agentWaits, w.ExecID)
	delete(a.waits, w.ExecID.String())
	if _, parked := a.parkedAgents[w.Call.Run.ExecID]; !parked {
		return // still running: it looks at its waits again when it stops
	}
	open, err := a.agentRepo.Waits(context.Background(), w.Call.Run)
	if err != nil {
		a.Log().Error("failed to load the waits of agent %s: %s", w.Call.Run.ExecID, err)
		a.sendLater(messaging.NewAsyncFunctionResultMessage(a.workflow.ID(), w.Call.Run.ExecID, workflow.NewFunctionOutput(workflow.FunctionWaiting, nil)))
		return
	}
	if len(open) == 0 {
		a.wakeAgent(w.Call.Run.ExecID)
	}
}

func failedOutput(text string) workflow.FunctionOutput {
	return workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": text})
}

// --- Events ---

func (a *WorkflowHandler) runEventWait(w *agents.Wait) {
	awakeable, err := a.awakeableRepo.FindByID(w.Reference)
	if errors.Is(err, repositories.ErrAwakeableNotFound) {
		awakeable = &internalworkflow.Awakeable{
			ID: w.Reference, WorkflowID: a.workflow.ID(), ExecID: w.ExecID, ThreadID: w.ExecID.Thread(),
			CreatedAt: w.Call.StartedAt, Status: internalworkflow.AwakeablePending,
		}
		if w.WakeAt != nil {
			awakeable.DeadlineAt, awakeable.Timeout = *w.WakeAt, w.WakeAt.Sub(w.Call.StartedAt)
		}
		err = a.awakeableRepo.Save(awakeable)
	}
	if err != nil {
		a.Log().Error("failed to load or save awakeable %s: %s", w.Reference, err)
		a.lookLater(w.ExecID, agentStoreRetry, 0)
		return
	}
	switch awakeable.Status {
	case internalworkflow.AwakeableResolved:
		a.finishWait(w, eventOutput(awakeable.Result))
	case internalworkflow.AwakeablePending:
		a.waitForEvent(w)
	default:
		a.finishWait(w, timedOutOutput())
	}
}

// waitForEvent keeps waiting, or gives up when the time is over and nobody answered in the meantime.
func (a *WorkflowHandler) waitForEvent(w *agents.Wait) {
	a.waits[w.ExecID.String()] = w.Reference // so a cancelled workflow closes it
	if w.WakeAt == nil {
		return
	}
	if left := time.Until(*w.WakeAt); left > 0 {
		a.lookLater(w.ExecID, left, 0)
		return
	}
	err := a.awakeableRepo.Close(w.Reference, internalworkflow.AwakeableTimedOut)
	switch {
	case errors.Is(err, repositories.ErrAwakeableNotFound):
		a.lookLater(w.ExecID, time.Second, 0) // it ended just now: read how
	case err != nil:
		a.Log().Error("failed to close awakeable %s: %s", w.Reference, err)
		a.lookLater(w.ExecID, agentStoreRetry, 0)
	default:
		a.finishWait(w, timedOutOutput())
	}
}

func eventOutput(data map[string]any) workflow.FunctionOutput {
	return workflow.NewFunctionSuccessOutput(map[string]any{"data": data, "timedOut": false})
}

func timedOutOutput() workflow.FunctionOutput {
	return workflow.NewFunctionSuccessOutput(map[string]any{"timedOut": true})
}

// --- Sub-workflows ---

func (a *WorkflowHandler) runChildWait(w *agents.Wait, every time.Duration) {
	childID := workflow.ID(w.Reference)
	child, err := a.workflowRepository.Get(w.Reference)
	switch {
	case errors.Is(err, repositories.ErrWorkflowNotFound):
		if refused := a.startChild(w, childID); refused != "" {
			a.finishWait(w, failedOutput(refused))
			return
		}
	case err != nil || child == nil:
		a.Log().Error("failed to load sub-workflow %s: %v", childID, err)
	case isFinalWorkflowState(child.State()):
		a.finishWait(w, a.childOutput(w, child.State().String(), child.AggregatedOutputSnapshot()))
		return
	}
	every = min(max(every, firstChildCheck), lastChildCheck)
	a.lookLater(w.ExecID, every, 2*every)
}

// startChild triggers the sub-workflow of a slow call. Triggering it twice is harmless, because its id
// is fixed. It returns a text when the workflow cannot run at all.
func (a *WorkflowHandler) startChild(w *agents.Wait, childID workflow.ID) string {
	args, err := a.waitArguments(w)
	if err != nil {
		return err.Error()
	}
	schemaID, _ := args["schemaId"].(string)
	if refusal := newExecutionRefusal(a.graphService, schemaID); refusal != nil {
		return refusal.Error()
	}
	above, err := a.ancestors()
	if err != nil {
		a.Log().Error("failed to load the workflows above %s: %s", a.workflow.ID(), err)
		return "" // tried again at the next look
	}
	if len(above) >= maxAgentDepth {
		return fmt.Sprintf("workflows may start other workflows at most %d levels deep", maxAgentDepth)
	}
	if w.FunctionID == system.AskAgentFullFunctionID && (schemaID == a.workflow.Graph().ID() || slices.Contains(above, schemaID)) {
		return "this agent is waiting for your answer, so you cannot ask it: answer with what you know, or with your question"
	}
	if ref, _ := a.workflowRepository.FindSubWorkflowRef(childID.String()); ref == nil {
		err := a.workflowRepository.SaveSubWorkflowRef(&internalworkflow.SubWorkflowRef{
			ParentWorkflowID: a.workflow.ID(), ParentThreadID: w.ExecID.Thread(), ParentExecID: w.ExecID,
			ChildWorkflowID: childID, ChildSchemaID: schemaID,
		})
		if err != nil {
			a.Log().Error("failed to save sub-workflow ref of %s: %s", childID, err)
			return "" // tried again at the next look
		}
	}
	input, _ := args["input"].(map[string]any)
	msg := messaging.NewTriggerWorkflowWithInputAndEnvMessage(schemaID, childID, input, a.workflow.Environment())
	if err := a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg); err != nil {
		a.Log().Error("failed to trigger sub-workflow %s: %s", childID, err)
	}
	return ""
}

// ancestors returns the schemas of the workflows above this one, the nearest first, up to
// maxAgentDepth of them.
func (a *WorkflowHandler) ancestors() ([]string, error) {
	var above []string
	ref, err := a.startedBy(a.workflow.ID())
	for err == nil && ref != nil && len(above) < maxAgentDepth {
		parentID := ref.ParentWorkflowID
		if ref, err = a.startedBy(parentID); err != nil {
			break
		}
		if ref != nil {
			above = append(above, ref.ChildSchemaID)
			continue
		}
		root, err := a.workflowRepository.Get(parentID.String())
		if err != nil {
			return nil, err
		}
		above = append(above, root.Graph().ID())
	}
	return above, err
}

// startedBy returns how another workflow started this one, or nil.
func (a *WorkflowHandler) startedBy(id workflow.ID) (*internalworkflow.SubWorkflowRef, error) {
	ref, err := a.workflowRepository.FindSubWorkflowRef(id.String())
	if errors.Is(err, repositories.ErrSubWorkflowRefNotFound) {
		return nil, nil
	}
	return ref, err
}

// childOutput is what the agent reads about a workflow that ended.
func (a *WorkflowHandler) childOutput(w *agents.Wait, state string, output map[string]any) workflow.FunctionOutput {
	if w.FunctionID == system.AgentWorkflowFullFunctionID {
		return a.ownWorkflowOutput(w.Reference, state, output)
	}
	if state != internalworkflow.StateFinished.String() {
		if w.FunctionID == system.AskAgentFullFunctionID {
			return failedOutput(fmt.Sprintf("the other agent gave no answer: its workflow %s ended with state %s", w.Reference, state))
		}
		return failedOutput(fmt.Sprintf("workflow %s ended with state %s", w.Reference, state))
	}
	if w.FunctionID != system.AskAgentFullFunctionID {
		return workflow.NewFunctionSuccessOutput(map[string]any{"workflowId": w.Reference, "status": state, "output": output})
	}
	child, err := a.workflowRepository.Get(w.Reference)
	if err != nil {
		return failedOutput(fmt.Sprintf("the answer in workflow %s could not be read", w.Reference))
	}
	schema := child.Graph().Schema()
	return workflow.NewFunctionSuccessOutput(map[string]any{"answer": schema.Answer(output)})
}

// ownWorkflowOutput is what an agent reads about a run of a workflow it wrote. A failed run is a result
// too: the agent looks at its steps and corrects the workflow.
func (a *WorkflowHandler) ownWorkflowOutput(runID, state string, output map[string]any) workflow.FunctionOutput {
	result := map[string]any{"runId": runID, "status": state}
	if state == internalworkflow.StateFinished.String() {
		result["output"] = output
		return workflow.NewFunctionSuccessOutput(result)
	}
	if trace, err := a.traceRepo.FindByWorkflowID(runID); err == nil && trace.Error != nil {
		result["error"] = *trace.Error
	}
	return workflow.NewFunctionSuccessOutput(result)
}

// --- Functions and approvals ---

func (a *WorkflowHandler) runFunctionWait(w *agents.Wait) {
	switch {
	case w.State == agents.WaitAccepted && asksPerson(w):
		a.followApproval(w)
	case w.State == agents.WaitRequested || w.Restartable:
		a.startFunctionWait(w)
	case w.State == agents.WaitStarted:
		a.finishWait(w, failedOutput(agents.OutcomeUnknown))
	}
	// An accepted call of any other function is answered from outside the engine.
}

func (a *WorkflowHandler) startFunctionWait(w *agents.Wait) {
	args, err := a.waitArguments(w)
	if err != nil {
		a.finishWait(w, failedOutput(err.Error()))
		return
	}
	if asksPerson(w) {
		if _, bound := args["onReject"]; !bound {
			args["onReject"] = "continue" // the agent reads a refusal as an answer, not as a failure
		}
	}
	// Written before the call starts: a call that cannot be repeated must never look unstarted.
	if err := a.agentRepo.SetWaitState(context.Background(), w.ExecID, agents.WaitStarted); err != nil {
		a.Log().Error("failed to save the start of agent wait %s: %s", w.ExecID, err)
		a.lookLater(w.ExecID, agentStoreRetry, 0)
		return
	}
	functionID := w.FunctionID
	if functionID == system.TurnOnWorkflowFullFunctionID {
		functionID = approval.RequestFullFunctionID
	}
	action := &workflowactions.RunFunctionAction{
		ThreadID: w.ExecID.Thread(), FunctionID: functionID, FunctionExecID: w.ExecID, Args: args,
	}
	msg := a.executeFunctionMessage(action)
	if err := a.Send(WorkflowFuncPoolName(a.workflow.ID()), msg); err != nil {
		a.finishWait(w, failedOutput(fmt.Sprintf("start %s: %s", w.FunctionID, err)))
		return
	}
	a.workflow.SetState(internalworkflow.StateRunning)
}

// waitArguments joins what the model wrote with the inputs bound on the node. Only the bound ones may
// name credentials: a reference in the model's text stays text.
func (a *WorkflowHandler) waitArguments(w *agents.Wait) (map[string]any, error) {
	var args, bound map[string]any
	if err := json.Unmarshal(w.Input, &args); err != nil {
		return nil, fmt.Errorf("read arguments: %w", err)
	}
	if err := json.Unmarshal(w.Bound, &bound); err != nil {
		return nil, fmt.Errorf("read bound inputs: %w", err)
	}
	if args == nil {
		args = make(map[string]any, len(bound)+1)
	}
	for name, value := range bound {
		resolved, err := a.workflow.ResolveSchemaValue(value)
		if err != nil {
			return nil, fmt.Errorf("bound input %q: %w", name, err)
		}
		bound[name] = resolved
	}
	maps.Copy(args, bound)
	return args, nil
}

// acceptWait records that a function will answer later.
func (a *WorkflowHandler) acceptWait(w *agents.Wait) {
	if err := a.agentRepo.SetWaitState(context.Background(), w.ExecID, agents.WaitAccepted); err != nil {
		a.Log().Error("failed to save agent wait %s as accepted: %s", w.ExecID, err)
	}
	if asksPerson(w) {
		a.workflow.SetState(internalworkflow.StateSleeping)
		a.persistWorkflowState()
		a.followApproval(w)
	}
}

// asksPerson reports whether a wait ends with the answer to an approval.
func asksPerson(w *agents.Wait) bool {
	return w.FunctionID == approval.RequestFullFunctionID || w.FunctionID == system.TurnOnWorkflowFullFunctionID
}

// turnOnWorkflow carries out the answer to an agent that asked to turn on a workflow it wrote
// (ADR-0112). Only the stored approval counts, and not what a message says about it. It runs before
// the call is closed, so a restart in between does it again.
func (a *WorkflowHandler) turnOnWorkflow(w *agents.Wait, output workflow.FunctionOutput) (workflow.FunctionOutput, error) {
	ap, err := a.approvalRepo.FindByExec(a.workflow.ID().String(), w.ExecID.String())
	switch {
	case errors.Is(err, repositories.ErrApprovalNotFound), err == nil && ap.Status == approval.StatusPending:
		if output.Status == workflow.FunctionSuccess {
			output = failedOutput("nobody answered yet")
		}
		return output, nil // nobody could be asked
	case err != nil:
		return output, err
	}
	result, err := ai.TurnOnWorkflow(a.agentWorkflows, w.Input, ap)
	if err != nil {
		return output, err
	}
	if ap.Status == approval.StatusApproved {
		// The schedule would be seen a little later without this, which could miss its first start.
		if err := a.Send(gen.Atom(actornames.CronSchedulerName), messaging.NewScheduleChangedMessage()); err != nil {
			a.Log().Warning("failed to tell the scheduler about a new schedule: %s", err)
		}
	}
	a.Log().Info("approval %s to turn on a workflow of an agent is %s", ap.ID, ap.Status)
	return workflow.NewFunctionSuccessOutput(result), nil
}

// followApproval waits for the answer of a person, or delivers the one that is already there.
func (a *WorkflowHandler) followApproval(w *agents.Wait) {
	ap, err := a.approvalRepo.FindByExec(a.workflow.ID().String(), w.ExecID.String())
	switch {
	case errors.Is(err, repositories.ErrApprovalNotFound):
		a.finishWait(w, failedOutput("the approval request was not found"))
	case err != nil:
		a.Log().Error("failed to load approval of agent wait %s: %s", w.ExecID, err)
		a.lookLater(w.ExecID, agentStoreRetry, 0)
	case ap.Status == approval.StatusPending:
		a.scheduleApprovalExpiry(w.ExecID, time.Until(ap.ExpiresAt))
	default:
		a.finishWait(w, ap.Output())
	}
}
