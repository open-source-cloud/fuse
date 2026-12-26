package workflow

import (
	"slices"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// JournalEntryType classifies what happened at this step
type JournalEntryType string

const (
	// JournalStepStarted a function step has started execution
	JournalStepStarted JournalEntryType = "step:started"
	// JournalStepCompleted a function step completed successfully
	JournalStepCompleted JournalEntryType = "step:completed"
	// JournalStepFailed a function step failed
	JournalStepFailed JournalEntryType = "step:failed"
	// JournalStepRetrying a function step is being retried
	JournalStepRetrying JournalEntryType = "step:retrying"
	// JournalThreadCreated a new thread was created
	JournalThreadCreated JournalEntryType = "thread:created"
	// JournalThreadDone a thread has finished
	JournalThreadDone JournalEntryType = "thread:finished"
	// JournalStateChanged the workflow state changed
	JournalStateChanged JournalEntryType = "state:changed"
	// JournalSleepStarted a sleep action has started
	JournalSleepStarted JournalEntryType = "sleep:started"
	// JournalSleepCompleted a sleep action completed
	JournalSleepCompleted JournalEntryType = "sleep:completed"
	// JournalAwakeableCreated an awakeable was created (waiting for external event)
	JournalAwakeableCreated JournalEntryType = "awakeable:created"
	// JournalAwakeableResolved an awakeable was resolved by an external system
	JournalAwakeableResolved JournalEntryType = "awakeable:resolved"
	// JournalSubWorkflowStarted a sub-workflow was started
	JournalSubWorkflowStarted JournalEntryType = "subworkflow:started"
	// JournalSubWorkflowCompleted a sub-workflow completed
	JournalSubWorkflowCompleted JournalEntryType = "subworkflow:completed"
	// JournalStepManualRetry a manual retry was requested for a failed node
	JournalStepManualRetry JournalEntryType = "step:manual-retry"
	// JournalForEachStarted a foreach iteration loop has started
	JournalForEachStarted JournalEntryType = "foreach:started"
	// JournalForEachIterationStarted an individual foreach iteration has started
	JournalForEachIterationStarted JournalEntryType = "foreach:iteration:started"
	// JournalForEachIterationCompleted an individual foreach iteration has completed
	JournalForEachIterationCompleted JournalEntryType = "foreach:iteration:completed"
	// JournalForEachCompleted all foreach iterations have completed
	JournalForEachCompleted JournalEntryType = "foreach:completed"
	// JournalReplayInput has the trigger input of a replay
	JournalReplayInput JournalEntryType = "replay:input"
	// JournalReplayStart names a step a replay starts from, with the input fields it replaces
	JournalReplayStart JournalEntryType = "replay:start"
	// JournalReplayResult has a step result that a replay uses again instead of running the step
	JournalReplayResult JournalEntryType = "replay:result"
	// JournalUndoBegun the execution failed or was cancelled, and starts to undo its steps (ADR-0095)
	JournalUndoBegun JournalEntryType = "undo:begun"
	// JournalUndoStarted the function that undoes a step has started
	JournalUndoStarted JournalEntryType = "undo:started"
	// JournalUndoAccepted the function that undoes a step will deliver its result later
	JournalUndoAccepted JournalEntryType = "undo:accepted"
	// JournalUndoRetrying the function that undoes a step failed and is tried again
	JournalUndoRetrying JournalEntryType = "undo:retrying"
	// JournalUndoCompleted a step was undone
	JournalUndoCompleted JournalEntryType = "undo:completed"
	// JournalUndoFailed a step could not be undone
	JournalUndoFailed JournalEntryType = "undo:failed"
	// JournalUndoSkipped a step is left as it is, and the entry says why
	JournalUndoSkipped JournalEntryType = "undo:skipped"
)

// isReplay reports whether the entry was written when a replay was created, before it ran.
func (t JournalEntryType) isReplay() bool {
	return t == JournalReplayInput || t == JournalReplayStart || t == JournalReplayResult
}

// JournalEntry is a single recorded event in the execution journal
type JournalEntry struct {
	Sequence       uint64                   `json:"sequence"`
	Timestamp      time.Time                `json:"timestamp"`
	Type           JournalEntryType         `json:"type"`
	ThreadID       uint16                   `json:"threadId"`
	FunctionNodeID string                   `json:"functionNodeId,omitempty"`
	ExecID         string                   `json:"execId,omitempty"`
	Input          map[string]any           `json:"input,omitempty"`
	Result         *workflow.FunctionResult `json:"result,omitempty"`
	State          State                    `json:"state,omitempty"`
	ParentThreads  []uint16                 `json:"parentThreads,omitempty"`
	Data           map[string]any           `json:"data,omitempty"`
}

// Journal is an append-only execution log that enables replay
type Journal struct {
	mu            sync.Mutex
	entries       []JournalEntry
	seq           uint64
	lastPersisted uint64
	failures      map[string]int // failed tries by execution id
}

// NewJournal creates a new empty Journal
func NewJournal() *Journal {
	return &Journal{entries: make([]JournalEntry, 0, 32), failures: map[string]int{}}
}

// Append adds a new entry to the journal, auto-assigning sequence and timestamp
func (j *Journal) Append(entry JournalEntry) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.seq++
	entry.Sequence = j.seq
	entry.Timestamp = time.Now()
	j.entries = append(j.entries, entry)
	j.countFailure(&entry)
}

func (j *Journal) countFailure(entry *JournalEntry) {
	if entry.Type == JournalStepFailed || entry.Type == JournalUndoRetrying {
		j.failures[entry.ExecID]++
	}
}

func (j *Journal) failedTries(execID string) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.failures[execID]
}

// Entries returns a copy of all journal entries
func (j *Journal) Entries() []JournalEntry {
	j.mu.Lock()
	defer j.mu.Unlock()
	cp := make([]JournalEntry, len(j.entries))
	copy(cp, j.entries)
	return cp
}

// LoadFrom replaces journal contents with persisted entries (for replay)
func (j *Journal) LoadFrom(entries []JournalEntry) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entries = entries
	j.failures = map[string]int{}
	for i := range entries {
		j.countFailure(&entries[i])
	}
	if len(entries) > 0 {
		j.seq = entries[len(entries)-1].Sequence
	}
	j.lastPersisted = j.seq
}

// LastSequence returns the highest sequence number in the journal
func (j *Journal) LastSequence() uint64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.seq
}

// NewEntries returns journal entries added since the last call to MarkPersisted.
// Used by the handler to determine what needs to be persisted.
func (j *Journal) NewEntries() []JournalEntry {
	j.mu.Lock()
	defer j.mu.Unlock()
	first := len(j.entries)
	for first > 0 && j.entries[first-1].Sequence > j.lastPersisted {
		first--
	}
	return slices.Clone(j.entries[first:])
}

// MarkPersisted marks all current entries as persisted
func (j *Journal) MarkPersisted() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.lastPersisted = j.seq
}

// AcceptedInput returns the trigger input that was saved with a workflow before it started: the one
// that Accept wrote or, for a replay, the one it takes from another execution. It returns false for a
// workflow that was saved without it.
func AcceptedInput(entries []JournalEntry) (map[string]any, bool) {
	for _, entry := range entries {
		if entry.Type == JournalReplayInput || (entry.Type == JournalStateChanged && entry.State == StateUntriggered) {
			return entry.Input, true
		}
	}
	return nil, false
}

// IsReplay reports whether the journal is of an execution that replays another one.
func IsReplay(entries []JournalEntry) bool {
	return len(entries) > 0 && entries[0].Type.isReplay()
}

// TriggerInput returns the data the trigger delivered to a workflow, read from its journal. It
// returns false when the trigger step never started. The trigger is the first step of a journal.
func TriggerInput(entries []JournalEntry) (map[string]any, bool) {
	for _, entry := range entries {
		if entry.Type == JournalStepStarted {
			return entry.Input, true
		}
	}
	return nil, false
}
