package workflow

import "fmt"

// undoTraces fills in how the steps of a trace were undone.
type undoTraces struct {
	trace   *ExecutionTrace
	stepIdx map[string]int            // by the exec ID of the step
	byExec  map[string]*StepUndoTrace // by the exec ID of the undo
}

func (u *undoTraces) read(entry *JournalEntry) {
	switch entry.Type {
	case JournalUndoStarted:
		stepExecID, _ := entry.Data[undoneStep].(string)
		if idx, ok := u.stepIdx[stepExecID]; ok {
			undo := newStepUndoTrace(entry, UndoRunning)
			undo.ExecID, undo.Input, undo.Attempt = entry.ExecID, entry.Input, 1
			u.byExec[entry.ExecID] = undo
			u.trace.Steps[idx].Undo = undo
		}
	case JournalUndoSkipped:
		if idx, ok := u.stepIdx[entry.ExecID]; ok {
			u.skipped(entry, idx)
		}
	case JournalUndoRetrying, JournalUndoCompleted, JournalUndoFailed:
		if undo := u.byExec[entry.ExecID]; undo != nil {
			undo.readResult(entry)
		}
	}
}

// skipped notes a step that was left as it is. One whose undo was stopped halfway keeps what it did.
func (u *undoTraces) skipped(entry *JournalEntry, idx int) {
	status, _ := entry.Data[undoSkippedStatus].(string)
	undo := u.trace.Steps[idx].Undo
	if undo == nil {
		undo = newStepUndoTrace(entry, UndoStatus(status))
		u.trace.Steps[idx].Undo = undo
	}
	undo.Status = UndoStatus(status)
	undo.end(entry)
}

func newStepUndoTrace(entry *JournalEntry, status UndoStatus) *StepUndoTrace {
	function, _ := entry.Data[undoFunction].(string)
	return &StepUndoTrace{Function: function, Status: status, StartedAt: entry.Timestamp}
}

func (t *StepUndoTrace) end(entry *JournalEntry) {
	ts := entry.Timestamp
	t.CompletedAt = &ts
	t.Duration = durationStr(ts.Sub(t.StartedAt))
}

func (t *StepUndoTrace) readResult(entry *JournalEntry) {
	switch entry.Type {
	case JournalUndoRetrying:
		t.Attempt++
	case JournalUndoCompleted:
		t.Status = UndoDone
		if entry.Result != nil {
			t.Output = &entry.Result.Output
		}
		t.Error = nil
		t.end(entry)
		return
	case JournalUndoFailed:
		t.Status = UndoFailed
		t.end(entry)
	}
	if entry.Result != nil && entry.Result.Output.Data["error"] != nil {
		reason := shorten(fmt.Sprintf("%v", entry.Result.Output.Data["error"]), maxUndoError)
		t.Error = &reason
	}
}
