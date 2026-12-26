package workflow

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/store"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// This file undoes the finished steps of an execution that fails or is cancelled (ADR-0095). All it
// knows comes from the journal, so after a restart it goes on where it stopped.

// ErrUndone is returned for a retry of an execution whose steps were undone.
var ErrUndone = errors.New("the steps of this execution were undone, so it cannot go on from the step that failed; replay it or start it from scratch")

// Fields of JournalEntry.Data.
const (
	journalTimedOut   = "timedOut"   // step:failed: no result came in time
	journalReused     = "reused"     // step:completed: a replay took the result from another execution
	journalLoop       = "loop"       // foreach:iteration:started: the loop
	journalLoopItem   = "item"       // foreach:iteration:started: what the loop gives to the iteration
	journalLoopExec   = "loopExecId" // foreach:iteration:started: the execution of the loop step
	journalLoopIndex  = "index"      // foreach:iteration:started: the place in the loop, from 0
	undoOutcome       = "outcome"    // undo:begun: the state the execution ends in
	undoReason        = "reason"     // undo:begun: why it ends
	undoNotRetried    = "notRetried" // undo:begun: failed steps whose next try was called off
	undoneStep        = "step"       // undo:started: the exec ID of the step it undoes
	undoFunction      = "function"   // undo:started and undo:skipped: the function that undoes the step
	undoSkippedStatus = "status"     // undo:skipped: one of the statuses below
)

// UndoStatus says what became of the undo of a step.
type UndoStatus string

const (
	// UndoRunning the step is being undone
	UndoRunning UndoStatus = "running"
	// UndoDone the step was undone
	UndoDone UndoStatus = "undone"
	// UndoFailed the step could not be undone
	UndoFailed UndoStatus = "failed"
	// UndoUnknown nobody knows if the step did its work, so it was left alone
	UndoUnknown UndoStatus = "unknown"
	// UndoStopped someone stopped the undoing before this step was undone
	UndoStopped UndoStatus = "stopped"
)

type stepOutcome int

const (
	stepRunning stepOutcome = iota
	stepDone
	stepFailed
	stepUnknown
)

type (
	// undoRun is the undoing of an execution.
	undoRun struct {
		outcome        State
		nodeID, reason string
		steps          []*stepToUndo // the last to end comes first
		next           int           // steps before this one need nothing more
		current        *stepToUndo
		// gaveUp has the steps nobody waits for any longer.
		gaveUp map[string]bool
	}

	// stepToUndo is one execution of a step that has an undo.
	stepToUndo struct {
		execID   string
		threadID uint16
		node     *Node
		outcome  stepOutcome
		// timedOut is set when a try gave no result in time. A later try that fails does not say
		// that the first one did nothing.
		timedOut bool
		// accepted is set when the result comes from outside, later.
		accepted bool
		started  uint64
		ended    uint64
		// outputs are the outputs the undo can read: the step's own and those before it.
		outputs map[string]any

		status       UndoStatus
		undoExecID   workflow.ExecID
		undoAccepted bool
		retries      int
	}

	// UndoAttempt is a function to run to undo a step.
	UndoAttempt struct {
		*workflowactions.RunFunctionAction
		// StepExecID is the execution of the step it undoes, and NodeID its node.
		StepExecID, NodeID string
		// InputError says why the function cannot run with its input.
		InputError string
		// Timeout limits this try. Zero is no limit.
		Timeout time.Duration
	}

	// UndoProgress is what the result of a function that undoes a step leads to.
	UndoProgress struct {
		Status UndoStatus
		// NodeID is the step.
		NodeID string
		// RetryIn is the pause before the next try, when Retry is set.
		Retry   bool
		RetryIn time.Duration
	}

	// UndoWait is a step that was running when the execution failed. How it ends says if there is
	// something to undo.
	UndoWait struct {
		ExecID      workflow.ExecID
		SubWorkflow bool
		// Timeout is the step's own limit, zero when it has none.
		Timeout time.Duration
	}

	// UndoCounts says how the undoing went, in steps.
	UndoCounts struct{ Undone, Failed, Unknown, Stopped int }
)

// BeginUndo starts to undo the steps of an execution that is about to end in the state outcome, for
// the given reason. notRetried are failed steps whose next try was called off. It changes nothing and
// returns false when there is nothing to undo.
func (w *Workflow) BeginUndo(outcome State, nodeID, reason string, notRetried []string) bool {
	if w.undo != nil || !w.graph.schema.hasUndo() {
		return false
	}
	begun := JournalEntry{
		Type:           JournalUndoBegun,
		FunctionNodeID: nodeID,
		Data:           map[string]any{undoOutcome: outcome.String(), undoReason: reason, undoNotRetried: notRetried},
	}
	run := &undoRun{outcome: outcome, nodeID: nodeID, reason: reason, gaveUp: map[string]bool{}}
	run.steps = w.stepsToUndo(append(w.journal.Entries(), begun), nil)
	if !slices.ContainsFunc(run.steps, (*stepToUndo).isOpen) {
		return false
	}
	w.undo = run
	w.journal.Append(begun)
	if w.State() != StateRunning {
		w.SetState(StateRunning)
	}
	for _, step := range run.steps {
		// An agent or an approval has done nothing until it answers, and may take days.
		if step.outcome == stepRunning && slices.Contains(notUndoFunctions, step.node.FunctionID()) {
			run.gaveUp[step.execID] = true
		}
	}
	w.refreshUndo()
	return true
}

// ResumeUndo rebuilds an execution that stopped while it undid its steps. It returns false for any
// other execution. A step that ran inside the process that stopped will give no result.
func (w *Workflow) ResumeUndo() bool {
	entries := w.journal.Entries()
	begun := lastBegun(entries)
	if begun == nil {
		return false
	}
	w.replayJournalEntries(entries)
	outcome, _ := begun.Data[undoOutcome].(string)
	reason, _ := begun.Data[undoReason].(string)
	w.undo = &undoRun{outcome: State(outcome), nodeID: begun.FunctionNodeID, reason: reason, gaveUp: map[string]bool{}}
	w.undo.steps = w.stepsToUndo(entries, nil)
	for _, step := range w.undo.steps {
		elsewhere := step.node.FunctionID() == system.SubWorkflowFullFunctionID ||
			(step.accepted && (!step.node.isResumable() || step.node.isTakenByWorker()) &&
				!slices.Contains(notUndoFunctions, step.node.FunctionID()))
		if step.outcome == stepRunning && !elsewhere {
			w.undo.gaveUp[step.execID] = true
		}
	}
	w.refreshUndo()
	return true
}

// HasUndo reports whether any step says how to undo it.
func (w *Workflow) HasUndo() bool {
	return w.graph.schema.hasUndo()
}

// Undoing reports whether the execution is undoing its steps.
func (w *Workflow) Undoing() bool {
	return w.undo != nil
}

// UndoWaits returns the steps that still run and have to end before the undoing starts.
func (w *Workflow) UndoWaits() []UndoWait {
	if w.undo == nil {
		return nil
	}
	var waits []UndoWait
	for _, step := range w.undo.steps {
		if step.outcome != stepRunning || step.status != "" {
			continue
		}
		wait := UndoWait{ExecID: workflow.ExecID(step.execID), SubWorkflow: step.node.FunctionID() == system.SubWorkflowFullFunctionID}
		if timeout := step.node.Schema().Timeout; timeout != nil {
			wait.Timeout = timeout.Execution.Duration()
		}
		waits = append(waits, wait)
	}
	return waits
}

// EndUndoWait records the result of a step that was still running. It returns false when nobody waits
// for the step.
func (w *Workflow) EndUndoWait(execID workflow.ExecID, result *workflow.FunctionResult) bool {
	if !w.isUndoWait(execID) {
		return false
	}
	w.SetResultFor(execID, result)
	w.refreshUndo()
	return true
}

// GiveUpUndoWait stops waiting for a step that was still running, so nobody knows how it ended.
func (w *Workflow) GiveUpUndoWait(execID workflow.ExecID) bool {
	if !w.isUndoWait(execID) {
		return false
	}
	w.undo.gaveUp[execID.String()] = true
	w.refreshUndo()
	return true
}

func (w *Workflow) isUndoWait(execID workflow.ExecID) bool {
	return slices.ContainsFunc(w.UndoWaits(), func(wait UndoWait) bool { return wait.ExecID == execID })
}

// refreshUndo reads the steps again and leaves alone those that may or may not have done their work.
func (w *Workflow) refreshUndo() {
	w.undo.steps = w.stepsToUndo(w.journal.Entries(), w.undo.gaveUp)
	w.undo.next, w.undo.current = 0, nil
	for _, step := range w.undo.steps {
		if step.status == UndoRunning {
			w.undo.current = step
		}
		if step.outcome == stepUnknown && step.status == "" && !step.config().EvenIfFailed {
			w.skipUndo(step, UndoUnknown)
		}
	}
}

func (w *Workflow) skipUndo(step *stepToUndo, status UndoStatus) {
	step.status = status
	w.journal.Append(JournalEntry{
		Type:           JournalUndoSkipped,
		ThreadID:       step.threadID,
		FunctionNodeID: step.node.ID(),
		ExecID:         step.execID,
		Data:           map[string]any{undoSkippedStatus: string(status), undoFunction: step.config().Function},
	})
}

// StepsLeftToUndo returns how many steps will be undone, as far as is known now.
func (w *Workflow) StepsLeftToUndo() int {
	left := 0
	for _, step := range w.undo.steps {
		if step.isOpen() || step.status == UndoRunning {
			left++
		}
	}
	return left
}

// undoFunctionOf returns the function that execID runs to undo a step, nil when it is something else.
func (w *Workflow) undoFunctionOf(execID workflow.ExecID) *Node {
	if w.undo == nil || execID == "" {
		return nil
	}
	for _, step := range w.undo.steps {
		if step.undoExecID == execID {
			return step.node.undo.node
		}
	}
	return nil
}

// NextUndo starts to undo the next step: the last one to end that is not undone yet. It returns nil
// when none is left. Call it when UndoWaits is empty.
func (w *Workflow) NextUndo() *UndoAttempt {
	run := w.undo
	for ; run.next < len(run.steps); run.next++ {
		step := run.steps[run.next]
		if !step.isOpen() {
			continue
		}
		run.next++
		run.current = step
		step.status, step.undoExecID = UndoRunning, workflow.NewExecID(step.threadID)
		attempt := w.undoAttempt(step)
		w.journal.Append(JournalEntry{
			Type:           JournalUndoStarted,
			ThreadID:       step.threadID,
			FunctionNodeID: step.node.ID(),
			ExecID:         step.undoExecID.String(),
			Input:          attempt.Args,
			Data:           map[string]any{undoneStep: step.execID, undoFunction: step.config().Function},
		})
		return attempt
	}
	return nil
}

// CurrentUndo returns the undo in progress, to run it again, and nil when there is none. With waiting
// set, somebody outside is working on it and will deliver the result.
func (w *Workflow) CurrentUndo() (attempt *UndoAttempt, waiting bool) {
	if w.undo == nil || w.undo.current == nil {
		return nil, false
	}
	step := w.undo.current
	waiting = step.undoAccepted && !step.node.undo.node.isResumable()
	step.undoAccepted = waiting
	return w.undoAttempt(step), waiting
}

// undoAttempt computes the input of an undo. Every try does, because secrets are not in the journal.
func (w *Workflow) undoAttempt(step *stepToUndo) *UndoAttempt {
	outputs := store.New()
	outputs.MergeWith(maps.Clone(step.outputs))
	edge := step.node.undo.edgeFrom(step.node)
	args, err := w.inputMappingFrom(outputs, edge, edge.Input())
	attempt := &UndoAttempt{
		RunFunctionAction: &workflowactions.RunFunctionAction{
			ThreadID:       step.threadID,
			FunctionID:     step.config().Function,
			FunctionExecID: step.undoExecID,
			Args:           args,
		},
		StepExecID: step.execID,
		NodeID:     step.node.ID(),
		Timeout:    step.config().timeout(),
	}
	if err != nil {
		attempt.InputError = err.Error()
	}
	return attempt
}

// SetUndoResult records the result of the undo in progress and says what comes next. ok is false for a
// result nobody waits for.
func (w *Workflow) SetUndoResult(execID workflow.ExecID, result *workflow.FunctionResult) (progress UndoProgress, ok bool) {
	if w.undo == nil || w.undo.current == nil || w.undo.current.undoExecID != execID {
		return UndoProgress{}, false
	}
	step := w.undo.current
	entry := JournalEntry{ThreadID: step.threadID, FunctionNodeID: step.node.ID(), ExecID: execID.String(), Result: result}
	progress = UndoProgress{NodeID: step.node.ID(), Status: UndoRunning}
	policy := step.config().retryPolicy()
	switch {
	case result.IsAccepted() && !step.undoAccepted: // the second one is a result without data
		entry.Type = JournalUndoAccepted
		step.undoAccepted = true
	case result.Output.Status == workflow.FunctionSuccess:
		entry.Type = JournalUndoCompleted
		step.status = UndoDone
	case step.retries < policy.MaxAttempts && w.undoAttempt(step).InputError == "":
		entry.Type = JournalUndoRetrying
		progress.Retry, progress.RetryIn = true, policy.DelayFor(step.retries)
		step.retries++
		step.undoAccepted = false
	default:
		entry.Type = JournalUndoFailed
		step.status = UndoFailed
	}
	w.journal.Append(entry)
	progress.Status = step.status
	if step.status != UndoRunning {
		w.undo.current = nil
	}
	return progress, true
}

// StopUndo leaves the steps that are not undone yet as they are.
func (w *Workflow) StopUndo() {
	for _, step := range w.undo.steps {
		if step.status == UndoRunning || step.isOpen() {
			w.skipUndo(step, UndoStopped)
		}
	}
	w.undo.current = nil
}

// EndUndo puts the execution in its final state. It is an error when a step could not be undone, also
// for one that was cancelled, because somebody has to look at it.
func (w *Workflow) EndUndo() (nodeID, reason string, counts UndoCounts) {
	run := w.undo
	w.undo = nil
	nodes := map[UndoStatus][]string{}
	for _, step := range run.steps {
		if !slices.Contains(nodes[step.status], step.node.ID()) {
			nodes[step.status] = append(nodes[step.status], step.node.ID())
		}
		switch step.status {
		case UndoDone:
			counts.Undone++
		case UndoFailed:
			counts.Failed++
		case UndoUnknown:
			counts.Unknown++
		case UndoStopped:
			counts.Stopped++
		}
	}

	nodeID, reason = run.nodeID, run.reason
	if run.outcome == StateCancelled {
		if counts.Failed == 0 {
			w.SetState(StateCancelled)
			return "", "", counts
		}
		nodeID, reason = nodes[UndoFailed][0], "the workflow was cancelled"
	}
	notes := undoNotes(nodes)
	if notes == "" && nodeID != "" {
		w.SetState(StateError)
		return nodeID, reason, counts
	}
	if notes != "" {
		reason = shorten(reason, maxReasonBeforeNotes) + notes
	}
	w.failAt(nodeID, reason)
	return nodeID, reason, counts
}

// The trace keeps 2048 characters of an error, and what was not undone must be among them.
const (
	maxReasonBeforeNotes = 1000
	maxUndoError         = 2000
	maxNamedNodes        = 5
)

// undoNotes tells what somebody has to look at.
func undoNotes(nodes map[UndoStatus][]string) string {
	var notes strings.Builder
	for _, note := range []struct {
		status UndoStatus
		text   string
	}{
		{UndoFailed, "could not undo: %s"},
		{UndoUnknown, "not undone, because nobody knows if it did its work: %s"},
		{UndoStopped, "not undone, because the undoing was stopped: %s"},
	} {
		names := nodes[note.status]
		if len(names) == 0 {
			continue
		}
		list := strings.Join(names[:min(len(names), maxNamedNodes)], ", ")
		if more := len(names) - maxNamedNodes; more > 0 {
			list += fmt.Sprintf(" and %d more", more)
		}
		notes.WriteString("; " + fmt.Sprintf(note.text, list))
	}
	return notes.String()
}

func shorten(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

func (s *stepToUndo) config() *UndoConfig { return s.node.undo.config }

// isOpen reports whether something is left to do for the step: undo it, or see how it ends.
func (s *stepToUndo) isOpen() bool {
	if s.status != "" {
		return false
	}
	return s.outcome == stepDone || s.outcome == stepRunning || s.outcome == stepUnknown || s.config().EvenIfFailed
}

// end returns where the step stands in the order: its end, and after all the others without one.
func (s *stepToUndo) end() uint64 {
	if s.outcome == stepRunning || s.ended == 0 {
		return math.MaxUint64
	}
	return s.ended
}

// lastBegun returns the entry that started the undoing that is still open, nil when there is none.
func lastBegun(entries []JournalEntry) *JournalEntry {
	for i := len(entries) - 1; i >= 0; i-- {
		switch {
		case entries[i].Type == JournalUndoBegun:
			return &entries[i]
		case entries[i].Type == JournalStateChanged && entries[i].State.IsTerminal():
			return nil
		}
	}
	return nil
}

func isUndoing(entries []JournalEntry) bool { return lastBegun(entries) != nil }

// WasUndone reports whether an execution undid any of its steps, or tried to.
func WasUndone(entries []JournalEntry) bool {
	return slices.ContainsFunc(entries, func(entry JournalEntry) bool { return entry.Type == JournalUndoStarted })
}

// iterationData keeps the place of an iteration in its loop, and what the loop gave to it, which the undo
// of a step inside can read. A workflow without undo does not need the latter.
func (w *Workflow) iterationData(loopExecID workflow.ExecID, index int, loopID string, input map[string]any) map[string]any {
	data := map[string]any{journalLoopExec: loopExecID.String(), journalLoopIndex: index}
	if w.graph.schema.hasUndo() {
		data[journalLoop], data[journalLoopItem] = loopID, input
	}
	return data
}

// undoReader follows a journal and keeps the outputs as they were at each moment, because a step in a
// loop has another one each time.
type undoReader struct {
	w          *Workflow
	outputs    map[string]any
	iterations map[uint16]map[string]any
	steps      map[string]*stepToUndo // by the exec ID of the step
	undoes     map[string]*stepToUndo // by the exec ID of the undo
	order      []*stepToUndo
}

// stepsToUndo returns the executions of the steps that have an undo, the last to end first. Steps in
// gaveUp ended in a way nobody knows.
func (w *Workflow) stepsToUndo(entries []JournalEntry, gaveUp map[string]bool) []*stepToUndo {
	r := &undoReader{
		w:          w,
		outputs:    map[string]any{},
		iterations: map[uint16]map[string]any{},
		steps:      map[string]*stepToUndo{},
		undoes:     map[string]*stepToUndo{},
	}
	for i := range entries {
		r.read(&entries[i])
	}
	steps := slices.DeleteFunc(r.order, func(s *stepToUndo) bool { return s.node == nil })
	for _, step := range steps {
		if (step.outcome == stepRunning && gaveUp[step.execID]) || (step.outcome == stepFailed && step.timedOut) {
			step.outcome = stepUnknown
		}
	}
	slices.SortStableFunc(steps, func(a, b *stepToUndo) int {
		return cmp.Or(cmp.Compare(b.end(), a.end()), cmp.Compare(b.started, a.started))
	})
	return steps
}

func (r *undoReader) read(entry *JournalEntry) {
	switch entry.Type {
	case JournalThreadCreated:
		delete(r.iterations, entry.ThreadID)
	case JournalForEachIterationStarted:
		loopID, _ := entry.Data[journalLoop].(string)
		item, _ := entry.Data[journalLoopItem].(map[string]any)
		r.iterations[entry.ThreadID] = map[string]any{loopID: item}
	case JournalReplayResult:
		if entry.Result != nil && r.w.graph.loopSteps()[entry.FunctionNodeID] != "" {
			r.outputs[entry.FunctionNodeID] = entry.Result.Output.Data
		}
	case JournalStepStarted:
		r.stepStarted(entry)
	case JournalStepRetrying:
		if step := r.steps[entry.ExecID]; step != nil {
			step.outcome, step.accepted = stepRunning, false
		}
	case JournalStepCompleted, JournalStepFailed:
		r.stepEnded(entry)
	default:
		r.readUndo(entry)
	}
}

func (r *undoReader) stepStarted(entry *JournalEntry) {
	node, err := r.w.graph.FindNode(entry.FunctionNodeID)
	if err != nil || node.undo == nil || entry.Data[journalInputError] != nil {
		return // one with an input error never ran
	}
	step := &stepToUndo{execID: entry.ExecID, threadID: entry.ThreadID, node: node, started: entry.Sequence}
	step.outputs = r.visibleTo(entry.ThreadID)
	delete(step.outputs, node.ID()) // from an earlier time around a loop
	r.steps[entry.ExecID] = step
	r.order = append(r.order, step)
}

func (r *undoReader) stepEnded(entry *JournalEntry) {
	if entry.Result == nil {
		return
	}
	nodeID, data := entry.FunctionNodeID, entry.Result.Output.Data
	if audit, exists := r.w.auditLog.Get(entry.ExecID); exists {
		data = r.w.withTriggerInput(audit, data)
	}
	r.outputs[nodeID] = data
	if iteration := r.iterations[entry.ThreadID]; iteration != nil {
		iteration[nodeID] = entry.Result.Output.Data
	}

	step := r.steps[entry.ExecID]
	switch {
	case step == nil:
		return
	case entry.Data[journalReused] == true:
		step.node = nil // another execution ran it
		delete(r.steps, entry.ExecID)
		return
	case entry.Type == JournalStepFailed:
		step.outcome = stepFailed
		step.timedOut = step.timedOut || entry.Data[journalTimedOut] == true
	case entry.Result.IsAccepted() && !step.accepted:
		step.accepted = true
		return
	default:
		step.outcome = stepDone
	}
	step.ended = entry.Sequence
	step.outputs = r.visibleTo(entry.ThreadID)
}

func (r *undoReader) readUndo(entry *JournalEntry) {
	switch entry.Type {
	case JournalUndoBegun:
		for _, execID := range stringsOf(entry.Data[undoNotRetried]) {
			if step := r.steps[execID]; step != nil {
				step.outcome = stepFailed
			}
		}
	case JournalUndoStarted:
		execID, _ := entry.Data[undoneStep].(string)
		if step := r.steps[execID]; step != nil {
			step.status, step.undoExecID = UndoRunning, workflow.ExecID(entry.ExecID)
			r.undoes[entry.ExecID] = step
		}
	case JournalUndoSkipped:
		if step := r.steps[entry.ExecID]; step != nil {
			status, _ := entry.Data[undoSkippedStatus].(string)
			step.status = UndoStatus(status)
		}
	case JournalUndoAccepted, JournalUndoRetrying, JournalUndoCompleted, JournalUndoFailed:
		if step := r.undoes[entry.ExecID]; step != nil {
			step.readResult(entry.Type)
		}
	}
}

func (s *stepToUndo) readResult(entryType JournalEntryType) {
	switch entryType {
	case JournalUndoAccepted:
		s.undoAccepted = true
	case JournalUndoRetrying:
		s.undoAccepted = false
		s.retries++
	case JournalUndoCompleted:
		s.status = UndoDone
	case JournalUndoFailed:
		s.status = UndoFailed
	}
}

// visibleTo returns the outputs a step on the thread can read now.
func (r *undoReader) visibleTo(threadID uint16) map[string]any {
	view := maps.Clone(r.outputs)
	maps.Copy(view, r.iterations[threadID])
	return view
}

// stringsOf reads a list of strings that may come from JSON.
func stringsOf(value any) []string {
	if list, ok := value.([]string); ok {
		return list
	}
	items, _ := value.([]any)
	list := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			list = append(list, text)
		}
	}
	return list
}
