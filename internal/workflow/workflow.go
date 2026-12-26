// Package workflow has all the types and functions for defining and handling Workflows
package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"

	"github.com/open-source-cloud/fuse/internal/typeschema"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/store"
	"github.com/open-source-cloud/fuse/pkg/strutil"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type (
	// State defines the State type
	State string
)

func (s State) String() string {
	return string(s)
}

// IsValid reports whether this is one of the states a workflow can be in.
func (s State) IsValid() bool {
	switch s {
	case StateUntriggered, StateRunning, StateSleeping, StateFinished, StateError, StateCancelled:
		return true
	}
	return false
}

// IsTerminal reports whether a workflow in this state has ended.
func (s State) IsTerminal() bool {
	return s == StateFinished || s == StateError || s == StateCancelled
}

//goland:noinspection GoUnusedConst
const (
	// StateUntriggered Workflow untriggered state (new)
	StateUntriggered State = "untriggered"
	// StateRunning Workflow running state
	StateRunning State = "running"
	// StateSleeping Workflow sleeping state
	StateSleeping State = "sleeping"
	// StateFinished Workflow finished state (finished with success)
	StateFinished State = "finished"
	// StateError Workflow error state (finished with error)
	StateError State = "error"
	// StateCancelled Workflow cancelled state (terminated by user/system)
	StateCancelled State = "cancelled"
)

const (
	logMsgFailedParamValidation = "Failed param validation"
	logMsgErrorParsingValue     = "Error parsing value"
)

// New creates a new Workflow from an already generated ID and a provided WorkflowGraph.
// environment is the resolution scope (ADR-0031) chosen at trigger time; it is persisted so
// replay resolves secrets against the same environment. An empty value means the engine
// default applies (the caller resolves it before building the resolver).
func New(id workflow.ID, graph *Graph, environment string) *Workflow {
	return &Workflow{
		id:               id,
		graph:            graph,
		environment:      environment,
		journal:          NewJournal(),
		auditLog:         NewAuditLog(),
		retryTracker:     NewRetryTracker(),
		threads:          newThreads(),
		stepKeys:         newStepKeys(),
		aggregatedOutput: store.New(),
		state: RunningState{
			currentState: StateUntriggered,
		},
	}
}

// SetTriggerInput sets the data the trigger delivered. Call it before Trigger. The trigger
// node receives it as its input, and its fields are readable downstream through a flow
// mapping from the trigger node, merged under that node's own output.
func (w *Workflow) SetTriggerInput(input map[string]any) {
	w.triggerInput = input
}

// SetSecretResolver injects the secret resolver used to resolve {{secret:NAME}}
// references and source:"secret" mappings during input mapping. The actor calls
// this at Init on both the new and replay paths, since the resolver is a runtime
// dependency that is not persisted with the workflow.
func (w *Workflow) SetSecretResolver(r secrets.Resolver) {
	w.secretResolver = r
}

// ResolveSchemaValue resolves any {{secret:NAME}} and {{credential:ID.FIELD}} references embedded
// in a schema string value, wrapping the whole result as a SecretValue so it is redacted in every
// sink. Non-string or reference-free values pass through unchanged.
func (w *Workflow) ResolveSchemaValue(value any) (any, error) {
	s, ok := value.(string)
	if !ok || (!secrets.HasSecretRef(s) && !secrets.HasCredentialRef(s)) {
		return value, nil
	}
	reveal := func(name string) (string, error) {
		sv, err := w.secretValueByName(name)
		if err != nil {
			return "", err
		}
		return sv.Reveal(), nil
	}
	// Credential refs map to the reserved cred/<id>/<field> secret name and resolve via the same
	// environment-scoped resolver.
	ref := secrets.Ref{Template: s}
	resolved, err := ref.Read(reveal)
	if err != nil {
		return nil, err
	}
	return secrets.NewSecretValue(resolved).WithRef(ref), nil
}

// resolveSecret resolves a SourceSecret mapping (the secret name) to a SecretValue.
func (w *Workflow) resolveSecret(name string) (secrets.SecretValue, error) {
	return w.secretValueByName(name)
}

// resolveCredential resolves a SourceCredential mapping. variable holds "<id>.<field>"; it is
// split on the LAST dot (so ids may contain dots) and read from the reserved cred/<id>/<field>
// secret name, scoped to this workflow's environment (ADR-0031).
func (w *Workflow) resolveCredential(variable string) (secrets.SecretValue, error) {
	dot := strings.LastIndex(variable, ".")
	if dot <= 0 || dot == len(variable)-1 {
		return secrets.SecretValue{}, fmt.Errorf("invalid credential reference %q: expected \"<id>.<field>\"", variable)
	}
	return w.secretValueByName(secrets.CredentialSecretName(variable[:dot], variable[dot+1:]))
}

// secretValueByName resolves a secret by name, scoped to this workflow's environment.
func (w *Workflow) secretValueByName(name string) (secrets.SecretValue, error) {
	if w.secretResolver == nil {
		return secrets.SecretValue{}, fmt.Errorf("secret %q referenced but no secret store is configured", name)
	}
	value, err := w.secretResolver.Resolve(context.Background(), string(w.id), name)
	return value.WithRef(secrets.Ref{Name: name}), err
}

type (
	// Workflow defines a Workflow
	Workflow struct {
		id               workflow.ID
		graph            *Graph
		environment      string
		journal          *Journal
		auditLog         *AuditLog
		retryTracker     *RetryTracker
		threads          *threads
		stepKeys         *stepKeys
		aggregatedOutput *store.KV
		// triggerInput is the data the trigger delivered (HTTP body, webhook payload, message).
		// It is journaled as the trigger step's input, so replay does not need it again.
		triggerInput map[string]any
		// runMetadata is what lists of runs can be filtered by, see SetRunMetadata.
		runMetadata map[string]string
		// inputErrors holds, by exec ID, why a step cannot run with the input it was given.
		inputErrors map[string]string
		state       RunningState
		// secretResolver resolves secret references during input mapping. It is a
		// non-serializable runtime dependency injected by the actor at Init (set on
		// both the new and replay paths); nil when no secret store is wired.
		secretResolver secrets.Resolver
		replay         *replayState
		undo           *undoRun // nil until the execution starts to undo its steps
	}

	// RunningState defines the Workflow running state
	RunningState struct {
		mu           sync.RWMutex
		currentState State
	}
)

// Accept sets the data the trigger delivered and writes it to the journal, so a workflow that is
// saved before it starts can be started by any node, at any time, with Start.
func (w *Workflow) Accept(input map[string]any) {
	w.triggerInput = input
	w.SetRunMetadata(input)
	w.journal.Append(JournalEntry{Type: JournalStateChanged, State: StateUntriggered, Input: input})
}

// Start starts a saved workflow from its journal, which has the input it was accepted with or, for
// a replay, what it takes from another execution (ADR-0080). When the node that started it stopped before it
// saved the new state, the journal already has the first step, and the workflow resumes from it.
func (w *Workflow) Start() workflowactions.Action {
	entries := w.journal.Entries()
	if _, started := TriggerInput(entries); started {
		return w.Resume()
	}
	for _, entry := range entries {
		if entry.Type.isReplay() {
			w.loadReplayEntry(entry)
		}
	}
	if input, accepted := AcceptedInput(entries); accepted {
		w.triggerInput = input
	}
	return w.Trigger()
}

// Trigger triggers a new workflow, results in an Action to be acted upon by the responsible actor
func (w *Workflow) Trigger() workflowactions.Action {
	execID := workflow.NewExecID(0)
	triggerNode := w.graph.Trigger()
	_, _ = w.replay.startStep(triggerNode.ID(), nil, nil)

	triggerThread := w.threads.New(triggerNode.thread, execID)
	args := make(map[string]any, len(w.triggerInput))
	for k, v := range w.triggerInput {
		args[k] = v
	}
	w.auditLog.NewEntry(triggerThread.ID(), triggerNode.ID(), execID.String(), w.triggerInput)

	w.journal.Append(JournalEntry{
		Type:     JournalThreadCreated,
		ThreadID: triggerThread.ID(),
		ExecID:   execID.String(),
	})
	w.journal.Append(JournalEntry{
		Type:           JournalStepStarted,
		ThreadID:       triggerThread.ID(),
		FunctionNodeID: triggerNode.ID(),
		ExecID:         execID.String(),
		Input:          w.triggerInput,
	})

	return &workflowactions.RunFunctionAction{
		ThreadID:       triggerThread.ID(),
		FunctionID:     triggerNode.FunctionID(),
		FunctionExecID: execID,
		Args:           args,
	}
}

// Resume resumes a previously started Workflow by replaying its journal entries
// to reconstruct state, then determining the next action to take.
func (w *Workflow) Resume() workflowactions.Action {
	entries := w.journal.Entries()
	if len(entries) == 0 {
		return &workflowactions.NoopAction{}
	}

	lastCompletedThreadIDs := w.replayJournalEntries(entries)
	return w.buildResumeAction(entries, lastCompletedThreadIDs)
}

// ReplayEnded rebuilds a workflow whose journal already has its end, so it can be stored as ended.
// It changes nothing and returns false when the workflow has not ended.
func (w *Workflow) ReplayEnded() bool {
	entries := w.journal.Entries()
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type != JournalStateChanged {
			continue
		}
		if !entries[i].State.IsTerminal() {
			return false
		}
		w.replayJournalEntries(entries)
		return true
	}
	return false
}

// LastFailure returns the last step that failed and its result, nil when none did. Replay leaves
// the result of a failed step out of the audit log.
func (w *Workflow) LastFailure() (nodeID string, result *workflow.FunctionResult) {
	for _, entry := range w.journal.Entries() {
		if entry.Type != JournalStepFailed {
			continue
		}
		nodeID, result = entry.FunctionNodeID, entry.Result
		if step, exists := w.auditLog.Get(entry.ExecID); exists {
			nodeID = step.FunctionNodeID
		}
	}
	return nodeID, result
}

// replayJournalEntries replays journal entries to reconstruct workflow state.
// Returns the IDs of threads that completed during replay.
func (w *Workflow) replayJournalEntries(entries []JournalEntry) []uint16 {
	var lastCompletedThreadIDs []uint16
	loops := iterationThreads{}

	for _, entry := range entries {
		onIteration := loops.track(entry)
		w.stepKeys.read(&entry)
		switch entry.Type {
		case JournalReplayInput, JournalReplayStart, JournalReplayResult:
			w.loadReplayEntry(entry)
		case JournalThreadCreated:
			execID := workflow.ExecID(entry.ExecID)
			w.threads.New(entry.ThreadID, execID)
		case JournalStepStarted:
			w.auditLog.NewEntry(entry.ThreadID, entry.FunctionNodeID, entry.ExecID, entry.Input)
			_, _ = w.replay.startStep(entry.FunctionNodeID, nil, nil)
			if message, ok := entry.Data[journalInputError].(string); ok {
				w.setInputError(workflow.ExecID(entry.ExecID), message)
			}
			// Live runs move the thread to each step it starts; replay must do the same, or
			// Next() after a resumed step advances from the thread's first step again.
			if t := w.threads.Get(entry.ThreadID); t != nil {
				t.SetCurrentExecID(workflow.ExecID(entry.ExecID))
			}
		case JournalStepCompleted:
			w.applyResult(workflow.ExecID(entry.ExecID), entry.Result)
		case JournalStepRetrying:
			w.retryTracker.Increment(entry.ExecID)
		case JournalThreadDone:
			if onIteration {
				continue
			}
			t := w.threads.Get(entry.ThreadID)
			if t != nil {
				t.SetState(ThreadFinished)
			}
			lastCompletedThreadIDs = append(lastCompletedThreadIDs, entry.ThreadID)
		case JournalStateChanged:
			w.state.currentState = entry.State
		}
	}

	return lastCompletedThreadIDs
}

// buildResumeAction determines the next action after journal replay.
func (w *Workflow) buildResumeAction(entries []JournalEntry, lastCompletedThreadIDs []uint16) workflowactions.Action {
	var resumed []*workflowactions.RunFunctionAction
	for _, pt := range w.findPendingThreads(entries) {
		resumed = appendRuns(resumed, w.replayPendingThread(pt))
	}
	// A step that ended without its next one: the node stopped between the two.
	for _, threadID := range w.findHaltedThreads(entries) {
		resumed = appendRuns(resumed, w.Next(threadID))
	}
	switch len(resumed) {
	case 0:
	case 1:
		return resumed[0]
	default:
		return &workflowactions.RunParallelFunctionsAction{Actions: resumed}
	}

	// All steps completed: try Next() on the finished threads to advance
	for _, threadID := range lastCompletedThreadIDs {
		if w.alreadyAdvanced(threadID) {
			continue
		}
		action := w.Next(threadID)
		if action.Type() != workflowactions.ActionNoop {
			return action
		}
	}
	return &workflowactions.NoopAction{}
}

// appendRuns adds the functions that an action runs.
func appendRuns(runs []*workflowactions.RunFunctionAction, action workflowactions.Action) []*workflowactions.RunFunctionAction {
	switch action := action.(type) {
	case *workflowactions.RunFunctionAction:
		return append(runs, action)
	case *workflowactions.RunParallelFunctionsAction:
		return append(runs, action.Actions...)
	}
	return runs
}

// findHaltedThreads returns the threads whose current step has its result, while the journal has
// neither the step after it nor the end of the thread. Nothing would move them again. The iterations of a
// loop are left out: the loop goes on with the items that did not finish.
func (w *Workflow) findHaltedThreads(entries []JournalEntry) []uint16 {
	if w.Undoing() || w.State().IsTerminal() {
		return nil
	}
	loops := iterationThreads{}
	for _, entry := range entries {
		loops.track(entry)
	}
	var halted []uint16
	for threadID, step := range currentSteps(entries) {
		entry, exists := w.auditLog.Get(step.execID)
		if loops[threadID] || step.failed || step.results == 0 || !exists || entry.Result == nil {
			continue
		}
		// The first answer of an asynchronous step only says that it began.
		if step.results > 1 || !entry.Result.IsAccepted() {
			halted = append(halted, threadID)
		}
	}
	slices.Sort(halted)
	return halted
}

type pendingThread struct {
	threadID       uint16
	functionNodeID string
	execID         string
	input          map[string]any
}

// iterationThreads holds the IDs of the threads that run ForEach iterations while a journal is
// read. A resumed loop starts again from its first item, so the steps of its earlier iterations
// must not be resumed on their own.
type iterationThreads map[uint16]bool

// track follows the journal one entry at a time and reports whether the entry belongs to an
// iteration. A regular thread may later reuse the ID of a finished iteration.
func (it iterationThreads) track(entry JournalEntry) bool {
	switch entry.Type {
	case JournalForEachIterationStarted:
		it[entry.ThreadID] = true
	case JournalThreadCreated:
		delete(it, entry.ThreadID)
	}
	return it[entry.ThreadID]
}

// findPendingThreads finds threads that have a StepStarted but no StepCompleted/StepFailed, and
// the ones whose step was cut off while it worked in the process that stopped (isCutOff).
func (w *Workflow) findPendingThreads(entries []JournalEntry) []pendingThread {
	started := make(map[string]pendingThread) // execID -> pendingThread
	completed := make(map[string]bool)        // execID -> completed
	loops := iterationThreads{}

	for _, entry := range entries {
		onIteration := loops.track(entry)
		switch entry.Type {
		case JournalStepStarted:
			if onIteration {
				continue
			}
			started[entry.ExecID] = pendingThread{
				threadID:       entry.ThreadID,
				functionNodeID: entry.FunctionNodeID,
				execID:         entry.ExecID,
				input:          entry.Input,
			}
		case JournalStepCompleted, JournalStepFailed:
			completed[entry.ExecID] = true
		case JournalStepRetrying:
			delete(completed, entry.ExecID) // it failed, and waited for its next try
		}
	}

	var pending []pendingThread
	for execID, pt := range started {
		if !completed[execID] || w.isCutOff(pt) {
			pending = append(pending, pt)
		}
	}
	return pending
}

// isCutOff reports whether a step told the engine that its result would come later, the result
// never came, and it was being produced inside the process that stopped. Nobody else will deliver
// it, so the step runs again with the same execution id (ADR-0070). A step that waits for somebody
// outside, such as an external worker or an approval, is left waiting.
func (w *Workflow) isCutOff(pt pendingThread) bool {
	execID := workflow.ExecID(pt.execID)
	entry, exists := w.auditLog.Get(pt.execID)
	if !exists || entry.Result == nil || !entry.Result.IsAccepted() || !w.IsCurrentExec(execID) {
		return false
	}
	node, err := w.graph.FindNode(pt.functionNodeID)
	return err == nil && node.isResumable() && !w.alreadyAdvanced(pt.threadID)
}

// replayPendingThread creates a RunFunctionAction for a thread that was in-progress when execution stopped.
func (w *Workflow) replayPendingThread(pt pendingThread) workflowactions.Action {
	node, err := w.graph.FindNode(pt.functionNodeID)
	if err != nil {
		return &workflowactions.NoopAction{}
	}
	execID := workflow.ExecID(pt.execID)
	args, err := w.restoreSecrets(execID, node, pt.input)
	if err != nil && w.InputError(execID) == "" {
		w.setInputError(execID, err.Error())
	}
	return &workflowactions.RunFunctionAction{
		ThreadID:       pt.threadID,
		FunctionID:     node.FunctionID(),
		FunctionExecID: execID,
		Args:           args,
	}
}

// Next requests the next Action to be enacted by the responsible actor on this workflow
func (w *Workflow) Next(threadID uint16) workflowactions.Action {
	currentThread := w.threads.Get(threadID)
	currentAuditEntry, _ := w.auditLog.Get(currentThread.CurrentExecID().String())
	currentNode, _ := w.graph.FindNode(currentAuditEntry.FunctionNodeID)

	edges := successEdges(currentNode)
	if len(edges) == 1 && currentNode.IsConditional() && edges[0].Condition() != nil {
		// A lone conditional edge still depends on its condition.
		return w.nextWithMultipleOutputEdges(currentThread, currentNode)
	}
	switch len(edges) {
	case 0:
		currentThread.SetState(StateFinished)
		w.journal.Append(JournalEntry{
			Type:     JournalThreadDone,
			ThreadID: currentThread.ID(),
		})
		return w.startWaitingJoins(currentThread)
	case 1:
		edge := edges[0]
		if currentThread.isIteration() {
			return w.newRunFunctionAction(currentThread, edge)
		}
		if currentThread.ID() != edge.To().thread {
			currentThread.SetState(StateFinished)
			w.journal.Append(JournalEntry{
				Type:     JournalThreadDone,
				ThreadID: currentThread.ID(),
			})
		}
		if !w.joinReady(edge.To(), currentThread, nil) {
			return w.startWaitingJoins(currentThread)
		}
		return w.newRunFunctionAction(currentThread, edge)
	default: // >1
		return w.nextWithMultipleOutputEdges(currentThread, currentNode)
	}
}

// successEdges returns the node's output edges without the onError ones, which are only
// followed by HandleNodeFailure.
func successEdges(node *Node) []*Edge {
	edges := make([]*Edge, 0, len(node.OutputEdges()))
	for _, edge := range node.OutputEdges() {
		if !edge.schema.OnError {
			edges = append(edges, edge)
		}
	}
	return edges
}

func (w *Workflow) nextWithMultipleOutputEdges(currentThread *thread, currentNode *Node) workflowactions.Action {
	edges := w.filterOutputEdgesByConditionals(currentNode, w.outputsFor(currentThread))

	edgeCount := len(edges)
	// if no edges after conditional filtering, mark the thread as done and stop
	if edgeCount == 0 {
		currentThread.SetState(StateFinished)
		w.journal.Append(JournalEntry{
			Type:     JournalThreadDone,
			ThreadID: currentThread.ID(),
		})
		return w.startWaitingJoins(currentThread)
	}
	// if we only have 1 output after filtering conditional edges, let's just run that one
	if edgeCount == 1 {
		if !currentThread.isIteration() && currentThread.ID() != edges[0].To().thread {
			currentThread.SetState(StateFinished)
			w.journal.Append(JournalEntry{
				Type:     JournalThreadDone,
				ThreadID: currentThread.ID(),
			})
		}
		if !currentThread.isIteration() && !w.joinReady(edges[0].To(), currentThread, nil) {
			return w.startWaitingJoins(currentThread)
		}
		return w.newRunFunctionAction(currentThread, edges[0])
	}

	if currentThread.isIteration() {
		return w.nextInIteration(currentThread, currentNode, edges)
	}

	// more than 1 edge after filtering, let's run them in parallel
	parallelAction := &workflowactions.RunParallelFunctionsAction{
		Actions: make([]*workflowactions.RunFunctionAction, 0, len(edges)),
	}
	targets := make([]*Node, 0, len(edges))
	continues := false // a loop that a condition controls stays on this thread
	for _, edge := range edges {
		if slices.Contains(targets, edge.To()) {
			continue // two edges to the same node start it once
		}
		targets = append(targets, edge.To())
		continues = continues || (currentNode.IsConditional() && edge.To().thread == currentThread.ID())
	}
	if !continues {
		currentThread.SetState(StateFinished)
		w.journal.Append(JournalEntry{
			Type:     JournalThreadDone,
			ThreadID: currentThread.ID(),
		})
	}
	for _, target := range targets {
		// A branch that goes straight to a join waits there for the others.
		if w.joinReady(target, currentThread, targets) {
			edge := edges[slices.IndexFunc(edges, func(e *Edge) bool { return e.To() == target })]
			parallelAction.Actions = append(parallelAction.Actions, w.newRunFunctionAction(currentThread, edge))
		}
	}
	if len(parallelAction.Actions) == 0 {
		return w.startWaitingJoins(currentThread)
	}
	return parallelAction
}

// nextInIteration follows the edges out of a step of a loop, which all have to lead to the same step: an
// iteration has one thread.
func (w *Workflow) nextInIteration(iteration *thread, node *Node, edges []*Edge) workflowactions.Action {
	for _, edge := range edges[1:] {
		if edge.To() != edges[0].To() {
			return &workflowactions.FailAction{
				NodeID: node.ID(),
				Reason: fmt.Sprintf("the step starts two branches (%s and %s) inside a loop, which can only follow one; "+
					"put the branches in a workflow of their own and run it with system/subworkflow", edges[0].To().ID(), edge.To().ID()),
			}
		}
	}
	return w.newRunFunctionAction(iteration, edges[0])
}

func (w *Workflow) filterOutputEdgesByConditionals(currentNode *Node, outputs *store.KV) []*Edge {
	edges := successEdges(currentNode)
	if !currentNode.IsConditional() {
		return edges
	}

	var matchedEdges []*Edge
	var defaultEdge *Edge

	for _, edge := range edges {
		condition := edge.Condition()
		if condition == nil {
			matchedEdges = append(matchedEdges, edge)
			continue
		}

		if condition.Type == ConditionDefault {
			defaultEdge = edge
			continue
		}

		matches, err := EvaluateCondition(condition, outputs, currentNode)
		if err != nil {
			log.Error().Err(err).Str("edge", edge.ID()).Msg("condition evaluation failed")
			continue
		}
		if matches {
			matchedEdges = append(matchedEdges, edge)
		}
	}

	// If no conditions matched and there's a default edge, use it
	if len(matchedEdges) == 0 && defaultEdge != nil {
		matchedEdges = append(matchedEdges, defaultEdge)
	}

	return matchedEdges
}

// SetResultFor sets the result of a function execution in the workflow's AuditLog
func (w *Workflow) SetResultFor(functionExecID workflow.ExecID, result *workflow.FunctionResult) {
	w.setResult(functionExecID, result, nil)
}

// SetTimedOut fails a step that gave no result in time. The journal keeps that apart from other
// failures, because the function may have done its work (ADR-0095).
func (w *Workflow) SetTimedOut(functionExecID workflow.ExecID) {
	w.setResult(functionExecID, &workflow.FunctionResult{
		Output: workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": "execution timeout exceeded"}),
	}, map[string]any{journalTimedOut: true})
}

func (w *Workflow) setResult(functionExecID workflow.ExecID, result *workflow.FunctionResult, data map[string]any) {
	entry, exists := w.applyResult(functionExecID, result)
	if !exists {
		return
	}

	entryType := JournalStepCompleted
	if result.Output.Status != workflow.FunctionSuccess {
		entryType = JournalStepFailed
	}
	w.journal.Append(JournalEntry{
		Type:           entryType,
		ThreadID:       entry.ThreadID,
		FunctionNodeID: entry.FunctionNodeID,
		ExecID:         functionExecID.String(),
		Result:         result,
		Data:           data,
	})
}

// applyResult stores a step's result without journaling it, so replaying the journal does not grow it.
func (w *Workflow) applyResult(functionExecID workflow.ExecID, result *workflow.FunctionResult) (*AuditLogEntry, bool) {
	entry, exists := w.auditLog.Get(functionExecID.String())
	if !exists || result == nil {
		return nil, false
	}
	entry.Result = result
	w.aggregatedOutput.Set(entry.FunctionNodeID, w.withTriggerInput(entry, result.Output.Data))
	if t := w.threads.Get(entry.ThreadID); t != nil && t.isIteration() {
		t.iterationOutputs[entry.FunctionNodeID] = result.Output.Data
	}
	return entry, true
}

// withTriggerInput merges the trigger input under the trigger node's output, so edges from
// the trigger node can map fields of the payload. The node's own output wins on a clash.
func (w *Workflow) withTriggerInput(entry *AuditLogEntry, data map[string]any) map[string]any {
	if len(entry.Input) == 0 || !w.isTriggerNode(entry.FunctionNodeID) {
		return data
	}
	merged := make(map[string]any, len(entry.Input)+len(data))
	for k, v := range entry.Input {
		merged[k] = v
	}
	for k, v := range data {
		merged[k] = v
	}
	return merged
}

func (w *Workflow) isTriggerNode(nodeID string) bool {
	if w.graph == nil || w.graph.Trigger() == nil {
		return false
	}
	return w.graph.Trigger().ID() == nodeID
}

// RestoreAggregatedOutput loads per-node outputs persisted by an earlier run, without journaling them.
func (w *Workflow) RestoreAggregatedOutput(output map[string]any) {
	for nodeID, data := range output {
		w.aggregatedOutput.Set(nodeID, data)
	}
}

// AggregatedOutputSnapshot returns a shallow copy of per-node outputs accumulated during execution.
func (w *Workflow) AggregatedOutputSnapshot() map[string]any {
	return w.aggregatedOutput.Snapshot()
}

// RetryNode manually retries a failed node by creating a new exec_id.
// Preconditions: workflow is in StateError, the target execID has step:failed in journal.
// Returns the action to execute, or an error if preconditions are not met.
func (w *Workflow) RetryNode(failedExecID workflow.ExecID) (workflowactions.Action, error) {
	if w.State() != StateError {
		return nil, fmt.Errorf("cannot retry node: workflow is in state %s, expected error", w.State())
	}
	if WasUndone(w.journal.Entries()) {
		return nil, ErrUndone
	}

	// Look up the failed exec in the audit log
	entry, ok := w.auditLog.Get(failedExecID.String())
	if !ok {
		return nil, fmt.Errorf("exec %s not found in audit log", failedExecID)
	}

	// Verify the exec actually failed in the journal
	if !w.hasJournalEntryType(failedExecID.String(), JournalStepFailed) {
		return nil, fmt.Errorf("exec %s does not have a step:failed journal entry", failedExecID)
	}

	// Look up the node in the graph to get the function ID
	node, nodeErr := w.graph.FindNode(entry.FunctionNodeID)
	if nodeErr != nil {
		return nil, fmt.Errorf("node %s not found in graph: %w", entry.FunctionNodeID, nodeErr)
	}

	// Generate a new exec ID for the retry
	newExecID := workflow.NewExecID(entry.ThreadID)

	w.stepKeys.retry(newExecID.String(), failedExecID.String())
	// Record the manual retry link in the journal
	w.journal.Append(JournalEntry{
		Type:           JournalStepManualRetry,
		ThreadID:       entry.ThreadID,
		FunctionNodeID: entry.FunctionNodeID,
		ExecID:         newExecID.String(),
		Data:           map[string]any{"previousExecId": failedExecID.String()},
	})

	// The retry has the same input, so an input error stays. Only the secrets are read again.
	args, secretErr := w.restoreSecrets(failedExecID, node, entry.Input)
	var inputErr error
	if message := w.InputError(failedExecID); message != "" && !isSecretUnavailable(message) {
		inputErr = errors.New(message)
		w.setInputError(newExecID, message)
	} else if secretErr != nil {
		w.setInputError(newExecID, secretErr.Error())
	}

	// Create new audit log entry and step:started for the retry
	w.auditLog.NewEntry(entry.ThreadID, entry.FunctionNodeID, newExecID.String(), args)
	w.journal.Append(JournalEntry{
		Type:           JournalStepStarted,
		ThreadID:       entry.ThreadID,
		FunctionNodeID: entry.FunctionNodeID,
		ExecID:         newExecID.String(),
		Input:          args,
		Data:           journalDataFor(inputErr),
	})

	// Reset workflow state to running
	w.SetState(StateRunning)

	// Reset thread state to running
	th := w.threads.Get(entry.ThreadID)
	if th != nil {
		th.state = StateRunning
		th.currentExecID = newExecID
	}

	// Clear retry tracker for the failed exec
	w.retryTracker.Clear(failedExecID.String())

	return &workflowactions.RunFunctionAction{
		ThreadID:       entry.ThreadID,
		FunctionID:     node.FunctionID(),
		FunctionExecID: newExecID,
		Args:           args,
	}, nil
}

// hasJournalEntryType checks if the journal has an entry of the given type for the given execID.
func (w *Workflow) hasJournalEntryType(execID string, entryType JournalEntryType) bool {
	for _, e := range w.journal.Entries() {
		if e.ExecID == execID && e.Type == entryType {
			return true
		}
	}
	return false
}

// IsCurrentExec reports whether execID is the step its thread is on now. A result for any other
// step is late or repeated.
func (w *Workflow) IsCurrentExec(execID workflow.ExecID) bool {
	entry, exists := w.auditLog.Get(execID.String())
	if !exists {
		return false
	}
	t := w.threads.Get(entry.ThreadID)
	return t != nil && t.State() != ThreadFinished && t.CurrentExecID() == execID
}

// FailedTries counts how many times a step, or the undo of one, failed. The journal has them, so the count is the same
// after a restart.
func (w *Workflow) FailedTries(execID workflow.ExecID) int {
	return w.journal.failedTries(execID.String())
}

// HasStep reports whether execID is a step of the workflow, or the undo of one. The calls of an agent
// are not.
func (w *Workflow) HasStep(execID workflow.ExecID) bool {
	_, exists := w.auditLog.Get(execID.String())
	return exists || w.undoFunctionOf(execID) != nil
}

// IsWorkerStep reports whether a worker takes the step, or the function that undoes one (ADR-0097).
func (w *Workflow) IsWorkerStep(execID workflow.ExecID) bool {
	if function := w.undoFunctionOf(execID); function != nil {
		return function.isTakenByWorker()
	}
	entry, exists := w.auditLog.Get(execID.String())
	if !exists {
		return false
	}
	node, err := w.graph.FindNode(entry.FunctionNodeID)
	return err == nil && node.isTakenByWorker()
}

// AbandonedWorkerSteps returns the unfinished steps of loop iterations that workers may still take.
// A loop starts again from its first item when a workflow resumes, with other steps.
func (w *Workflow) AbandonedWorkerSteps() []workflow.ExecID {
	abandoned := make(map[workflow.ExecID]struct{})
	loops := iterationThreads{}
	for _, entry := range w.journal.Entries() {
		execID := workflow.ExecID(entry.ExecID)
		onIteration := loops.track(entry)
		switch entry.Type {
		case JournalStepStarted:
			if node, err := w.graph.FindNode(entry.FunctionNodeID); onIteration && err == nil && node.isTakenByWorker() {
				abandoned[execID] = struct{}{}
			}
		case JournalStepCompleted:
			if entry.Result != nil && !entry.Result.IsAccepted() {
				delete(abandoned, execID)
			}
		}
	}
	return slices.Collect(maps.Keys(abandoned))
}

// alreadyAdvanced reports whether a finished thread already started a thread that follows it.
// Advancing it again on resume would run those branches twice, for example when one branch of a
// fork is done and the other waits for an async result.
func (w *Workflow) alreadyAdvanced(threadID uint16) bool {
	t := w.threads.Get(threadID)
	if t == nil {
		return true
	}
	entry, exists := w.auditLog.Get(t.CurrentExecID().String())
	if !exists {
		return true
	}
	node, err := w.graph.FindNode(entry.FunctionNodeID)
	if err != nil {
		return true
	}
	for _, edge := range node.OutputEdges() {
		if edge.To().thread != threadID && w.threads.Get(edge.To().thread) != nil {
			return true
		}
	}
	return false
}

// ID Workflow ID
func (w *Workflow) ID() workflow.ID {
	return w.id
}

// Environment returns the resolution scope (ADR-0031) chosen at trigger time. It is persisted
// with the workflow so replay resolves secrets against the same environment.
func (w *Workflow) Environment() string {
	return w.environment
}

// State Workflow state
func (w *Workflow) State() State {
	w.state.mu.RLock()
	defer w.state.mu.RUnlock()
	return w.state.currentState
}

// SetState changes Workflow state
func (w *Workflow) SetState(state State) {
	w.state.mu.Lock()
	w.state.currentState = state
	w.state.mu.Unlock()
	w.journal.Append(JournalEntry{
		Type:  JournalStateChanged,
		State: state,
	})
}

// Fail ends the workflow in error for a reason that is not the failure of a step. The reason shows in
// its trace.
func (w *Workflow) Fail(reason string) {
	w.failAt("", reason)
}

// failAt is Fail for an end that also names the node behind it.
func (w *Workflow) failAt(nodeID, reason string) {
	data := map[string]any{"error": reason}
	if nodeID != "" {
		data["node"] = nodeID
	}
	w.state.mu.Lock()
	w.state.currentState = StateError
	w.state.mu.Unlock()
	w.journal.Append(JournalEntry{
		Type:  JournalStateChanged,
		State: StateError,
		Data:  data,
	})
}

// FailReason returns the reason given to Fail, or "" when a step is what failed. The node is the one
// named with the reason, if any.
func (w *Workflow) FailReason() (nodeID, reason string) {
	entries := w.journal.Entries()
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type == JournalStateChanged {
			reason, _ = entries[i].Data["error"].(string)
			nodeID, _ = entries[i].Data["node"].(string)
			return nodeID, reason
		}
	}
	return "", ""
}

// AllThreadsFinished returns true if all threads in this workflow have reached the finished state
func (w *Workflow) AllThreadsFinished() bool {
	return w.threads.AllFinished()
}

// Graph returns the workflow's graph
func (w *Workflow) Graph() *Graph {
	return w.graph
}

// Journal returns the workflow's execution journal
func (w *Workflow) Journal() *Journal {
	return w.journal
}

// AuditLog Workflow audit log
func (w *Workflow) AuditLog() *AuditLog {
	return w.auditLog
}

// Schema graph schema that defines the Workflow
func (w *Workflow) Schema() *GraphSchema {
	return w.graph.schema
}

// AuditLogJSON generates JSON from current AuditLog
func (w *Workflow) AuditLogJSON() string {
	json, _ := w.auditLog.MarshalJSON()
	return string(json)
}

// AuditLogTrace trace log helper to serialize AuditLog (only on trace level)
func (w *Workflow) AuditLogTrace() string {
	if zerolog.GlobalLevel() == zerolog.TraceLevel {
		return w.AuditLogJSON()
	}
	return ""
}

func (w *Workflow) newRunFunctionAction(currentThread *thread, edge *Edge) *workflowactions.RunFunctionAction {
	node := edge.To()
	threadID := node.thread
	if currentThread.isIteration() {
		// The body's static thread is shared by every iteration, so each one stays on its own.
		threadID = currentThread.ID()
	}
	execID := workflow.NewExecID(threadID)

	newOrCurrentThread := currentThread
	var args map[string]any
	var inputErr error
	if currentThread.ID() != threadID {
		newOrCurrentThread = w.threads.New(node.thread, execID)
		delete(w.stepKeys.iterations, node.thread)
		w.journal.Append(JournalEntry{
			Type:          JournalThreadCreated,
			ThreadID:      newOrCurrentThread.ID(),
			ExecID:        execID.String(),
			ParentThreads: node.parentThreads,
		})
		args, inputErr = w.resolveJoinInputs(node)
	} else {
		currentThread.SetCurrentExecID(execID)
		args, inputErr = w.inputMappingFrom(w.outputsFor(currentThread), edge, edge.Input())
	}
	args, inputErr = w.replay.startStep(node.ID(), args, inputErr)

	w.stepKeys.startStep(newOrCurrentThread.ID(), edge.To().ID(), execID.String())
	w.auditLog.NewEntry(newOrCurrentThread.ID(), edge.To().ID(), execID.String(), args)
	w.journal.Append(JournalEntry{
		Type:           JournalStepStarted,
		ThreadID:       newOrCurrentThread.ID(),
		FunctionNodeID: edge.To().ID(),
		ExecID:         execID.String(),
		Input:          args,
		Data:           journalDataFor(inputErr),
	})
	if inputErr != nil {
		w.setInputError(execID, inputErr.Error())
	}
	return &workflowactions.RunFunctionAction{
		ThreadID:       newOrCurrentThread.ID(),
		FunctionID:     edge.To().FunctionID(),
		FunctionExecID: execID,
		Args:           args,
	}
}

func (w *Workflow) resolveJoinInputs(node *Node) (map[string]any, error) {
	// Collect branch inputs from all input edges
	var branchInputs []BranchInput
	var inputErrs []error
	for _, inputEdge := range node.InputEdges() {
		if inputEdge.To() == node && w.edgeTaken(inputEdge) {
			branchData, err := w.inputMapping(inputEdge, inputEdge.Input())
			inputErrs = append(inputErrs, err)
			branchInputs = append(branchInputs, BranchInput{
				EdgeID:   inputEdge.ID(),
				ThreadID: inputEdge.From().Thread(),
				Data:     branchData,
			})
		}
	}

	// Apply merge strategy
	mergeConfig := DefaultMergeConfig()
	if node.Schema().Merge != nil {
		mergeConfig = *node.Schema().Merge
	}
	return ApplyMergeStrategy(mergeConfig, branchInputs), errors.Join(inputErrs...)
}

func (w *Workflow) inputMapping(edge *Edge, mappings []InputMapping) (map[string]any, error) {
	return w.inputMappingFrom(w.aggregatedOutput, edge, mappings)
}

// outputsFor returns the node outputs a thread sees: in a ForEach iteration, its own outputs on top
// of those from outside the loop.
func (w *Workflow) outputsFor(t *thread) *store.KV {
	if !t.isIteration() {
		return w.aggregatedOutput
	}
	view := w.aggregatedOutput.Snapshot()
	maps.Copy(view, t.iterationOutputs)
	outputs := store.New()
	outputs.MergeWith(view)
	return outputs
}

// inputMappingFrom resolves the input mappings of an edge, reading flow values from outputs. The error
// joins an ErrInputType for each value that does not fit its input; a missing value is not an error.
func (w *Workflow) inputMappingFrom(outputs *store.KV, edge *Edge, mappings []InputMapping) (map[string]any, error) {
	args := store.New()
	var inputErrs []error

	for _, mapping := range mappings {
		nodeTo := edge.To()
		if nodeTo == nil {
			log.Error().Str("edge", edge.ID()).Str("param", mapping.MapTo).
				Msg("Node to is nil")
			break
		}
		nodeToMetadata := nodeTo.FunctionMetadata()
		if nodeToMetadata == nil {
			log.Error().Str("edge", edge.ID()).Str("param", mapping.MapTo).
				Msg("Node to metadata is nil")
			break
		}

		inputParamSchema, exists := nodeToMetadata.Input.Parameters[mapping.MapTo]
		if !nodeToMetadata.Input.CustomParameters && !exists {
			log.Warn().Str("edge", edge.ID()).Str("param", mapping.MapTo).
				Msg("Input ParamSchema not found for input mapping")
			continue
		}

		allowCustomInputParameters := nodeToMetadata.Input.CustomParameters

		switch mapping.Source {
		case SourceSchema:
			if !w.validateInputMapping(&inputParamSchema, mapping.Value) {
				log.Error().
					Str("edge", edge.ID()).
					Str("param", mapping.MapTo).
					Str("type", fmt.Sprintf("%T", mapping.Value)).
					Msg(logMsgFailedParamValidation)
				if mapping.Value != nil {
					inputErrs = append(inputErrs, newInputTypeError(nodeTo.ID(), mapping.MapTo, inputParamSchema.Type, mapping.Value))
				}
				continue
			}
			value, err := w.ResolveSchemaValue(mapping.Value)
			if err != nil {
				log.Error().Err(err).Str("edge", edge.ID()).Str("param", mapping.MapTo).
					Msg("failed to resolve secret reference")
				continue
			}
			args.Set(mapping.MapTo, value)
		case SourceSecret:
			sv, err := w.resolveSecret(mapping.Variable)
			if err != nil {
				log.Error().Err(err).Str("edge", edge.ID()).Str("param", mapping.MapTo).
					Str("secret", mapping.Variable).Msg("failed to resolve secret")
				continue
			}
			args.Set(mapping.MapTo, sv)
		case SourceCredential:
			sv, err := w.resolveCredential(mapping.Variable)
			if err != nil {
				log.Error().Err(err).Str("edge", edge.ID()).Str("param", mapping.MapTo).
					Str("credential", mapping.Variable).Msg("failed to resolve credential")
				continue
			}
			args.Set(mapping.MapTo, sv)
		case SourceFlow:
			inputErrs = append(inputErrs, w.applyFlowMapping(args, outputs, edge, mapping, inputParamSchema, allowCustomInputParameters))
		}
	}

	return args.Raw(), errors.Join(inputErrs...)
}

// outputNode returns the node whose output a flow variable names, for example "report" in
// "report.file". It can be any earlier node, not only the one the edge leaves from.
func (w *Workflow) outputNode(edge *Edge, variable string) *Node {
	nodeID, _, found := strings.Cut(variable, ".")
	if found && w.graph != nil {
		if node, err := w.graph.FindNode(nodeID); err == nil {
			return node
		}
	}
	return edge.From()
}

// applyFlowMapping resolves a SourceFlow input mapping (a value forwarded from an upstream node's
// output) and writes it into args. It is split out of inputMapping to keep that method's
// cyclomatic complexity in check; the early returns here mirror the original per-mapping skips.
func (w *Workflow) applyFlowMapping(args, outputs *store.KV, edge *Edge, mapping InputMapping, inputParamSchema workflow.ParameterSchema, allowCustomInputParameters bool) error {
	outputParamName := strutil.AfterFirstDot(mapping.Variable)

	nodeFrom := w.outputNode(edge, mapping.Variable)
	if nodeFrom == nil {
		log.Error().Str("edge", edge.ID()).Str("param", outputParamName).
			Msg("Node from is nil")
		return nil
	}
	nodeFromMetadata := nodeFrom.FunctionMetadata()
	if nodeFromMetadata == nil {
		log.Error().Str("edge", edge.ID()).Str("param", outputParamName).
			Msg("Node from metadata is nil")
		return nil
	}

	outputParamSchema, exists := nodeFromMetadata.Output.Parameters[outputParamName]
	// The trigger payload is not described by the trigger function's metadata.
	// The logs below name the type of a value and never the value, which can be personal data.
	fromTrigger := w.isTriggerNode(nodeFrom.ID())
	if !allowCustomInputParameters && !exists && !fromTrigger {
		log.Error().Str("edge", edge.ID()).Str("param", outputParamName).
			Msgf("Output ParamSchema not found for input mapping")
		return nil
	}

	isArray := strings.HasPrefix(inputParamSchema.Type, "[]")
	rawValue := outputs.Get(mapping.Variable)
	// A value the upstream node did not set is not an error: the function sees the input as missing.
	typeError := func() error {
		if rawValue == nil {
			return nil
		}
		return newInputTypeError(edge.To().ID(), mapping.MapTo, inputParamSchema.Type, rawValue)
	}
	var value any
	switch {
	case inputParamSchema.Type == "" && allowCustomInputParameters:
		value = rawValue
	case isArray:
		// Parallel branches each contribute one element; validate against the upstream
		// output type (e.g. int from rand), then coerce to the slice-typed destination.
		var parsedScalar any
		var err error
		if outputParamSchema.Type == "" {
			parsedScalar = rawValue
		} else {
			parsedScalar, err = typeschema.ParseValue(outputParamSchema.Type, rawValue)
			if err != nil {
				log.Error().
					Str("edge", edge.ID()).
					Str("param", mapping.MapTo).
					Str("type", fmt.Sprintf("%T", rawValue)).
					Msg(logMsgErrorParsingValue)
				return typeError()
			}
		}
		if outputParamSchema.Type != "" && !w.validateInputMapping(&outputParamSchema, parsedScalar) {
			log.Error().
				Str("edge", edge.ID()).
				Str("param", mapping.MapTo).
				Str("type", fmt.Sprintf("%T", parsedScalar)).
				Msg(logMsgFailedParamValidation)
			return typeError()
		}
		value, err = typeschema.ParseValue(inputParamSchema.Type, parsedScalar)
		if err != nil {
			log.Error().
				Str("edge", edge.ID()).
				Str("param", mapping.MapTo).
				Str("type", fmt.Sprintf("%T", parsedScalar)).
				Msg(logMsgErrorParsingValue)
			return typeError()
		}
	default:
		var err error
		value, err = typeschema.ParseValue(inputParamSchema.Type, rawValue)
		if err != nil {
			log.Error().
				Str("edge", edge.ID()).
				Str("param", mapping.MapTo).
				Str("type", fmt.Sprintf("%T", rawValue)).
				Msg(logMsgErrorParsingValue)
			return typeError()
		}
		if !w.validateInputMapping(&inputParamSchema, value) {
			log.Error().
				Str("edge", edge.ID()).
				Str("param", mapping.MapTo).
				Str("type", fmt.Sprintf("%T", value)).
				Msg(logMsgFailedParamValidation)
			return typeError()
		}
	}

	if isArray && value == nil {
		return nil // the upstream node did not set this output
	}
	if isArray {
		currentArray := args.Get(mapping.MapTo)
		if currentArray != nil {
			currentArraySlice := reflect.ValueOf(currentArray)
			valueSlice := reflect.ValueOf(value)
			args.Set(mapping.MapTo, reflect.AppendSlice(currentArraySlice, valueSlice).Interface())
		} else {
			args.Set(mapping.MapTo, value)
		}
		return nil
	}

	// if the value is nil, and there is a default value, use the default value
	if value == nil && inputParamSchema.Default != nil {
		value = inputParamSchema.Default
	}

	args.Set(mapping.MapTo, value)
	return nil
}

func (w *Workflow) validateInputMapping(schema *workflow.ParameterSchema, value any) bool {
	return ValidateInputMapping(schema, value) == nil
}

// HandleNodeFailure handles a function failure with retry policy and error edge routing.
// Returns nil if the workflow should transition to StateError.
func (w *Workflow) HandleNodeFailure(threadID uint16, execID workflow.ExecID) workflowactions.Action {
	entry, exists := w.auditLog.Get(execID.String())
	if !exists {
		return nil
	}
	node, err := w.graph.FindNode(entry.FunctionNodeID)
	if err != nil {
		return nil
	}

	retryPolicy := w.getRetryPolicy(node)
	// A retry has the same input, so it cannot fix an input error.
	if retryPolicy != nil && w.InputError(execID) == "" {
		attempts := w.retryTracker.Increment(execID.String())
		if attempts <= retryPolicy.MaxAttempts {
			args, secretErr := w.restoreSecrets(execID, node, entry.Input)
			if secretErr == nil {
				w.journal.Append(JournalEntry{
					Type:           JournalStepRetrying,
					ThreadID:       threadID,
					FunctionNodeID: entry.FunctionNodeID,
					ExecID:         execID.String(),
				})
				return &workflowactions.RetryFunctionAction{
					RunFunctionAction: workflowactions.RunFunctionAction{
						ThreadID:       threadID,
						FunctionID:     node.FunctionID(),
						FunctionExecID: execID,
						Args:           args,
					},
					Delay:   retryPolicy.DelayFor(attempts - 1),
					Attempt: attempts,
				}
			}
			log.Error().Err(secretErr).Str("exec", execID.String()).Msg("the step is not retried")
		}
	}

	// Retries exhausted — check for error edges
	w.retryTracker.Clear(execID.String())
	return w.followErrorEdge(w.threads.Get(threadID), node)
}

// followErrorEdge moves on from a failed step to the step its onError edge leads to. It returns nil
// when there is no such edge: the caller sets StateError.
func (w *Workflow) followErrorEdge(currentThread *thread, node *Node) workflowactions.Action {
	errorEdges := w.findErrorEdges(node)
	if len(errorEdges) == 0 {
		return nil
	}
	// Mark source thread finished when error edge crosses to a different thread
	if !currentThread.isIteration() && currentThread.ID() != errorEdges[0].To().thread {
		currentThread.SetState(StateFinished)
		w.journal.Append(JournalEntry{
			Type:     JournalThreadDone,
			ThreadID: currentThread.ID(),
		})
	}
	return w.newRunFunctionAction(currentThread, errorEdges[0])
}

func (w *Workflow) getRetryPolicy(node *Node) *RetryPolicy {
	return node.Schema().Retry
}

func (w *Workflow) findErrorEdges(node *Node) []*Edge {
	var errorEdges []*Edge
	for _, edge := range node.OutputEdges() {
		if edge.schema.OnError {
			errorEdges = append(errorEdges, edge)
		}
	}
	return errorEdges
}
