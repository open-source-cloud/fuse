package repositories

import (
	"sync"
	"time"
)

type debounceWindow struct {
	key        slotGroupKey
	workflowID string
	open       bool
	firstAt    time.Time
	startAt    time.Time
}

// MemoryDebounceRepository is the DebounceRepository of an engine without a database. It takes the
// order in which workflows join for the order in which they were saved.
type MemoryDebounceRepository struct {
	mu     sync.Mutex
	now    func() time.Time
	open   map[slotGroupKey]*debounceWindow
	byID   map[string]*debounceWindow
	closed []string // the workflows that no longer wait, oldest first
}

// maxClosedDebounces bounds the ended workflows that the memory driver still knows.
const maxClosedDebounces = 10000

// NewMemoryDebounceRepository creates an empty MemoryDebounceRepository.
func NewMemoryDebounceRepository() *MemoryDebounceRepository {
	return &MemoryDebounceRepository{
		now: time.Now, open: make(map[slotGroupKey]*debounceWindow), byID: make(map[string]*debounceWindow),
	}
}

// Join adds the workflow to the open window of its key, or opens one.
func (r *MemoryDebounceRepository) Join(_ string, req DebounceRequest) (DebounceState, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if window, known := r.byID[req.WorkflowID]; known {
		return window.stateOf(req.WorkflowID), "", nil
	}
	now := r.now()
	key := slotGroupKey{schemaID: req.SchemaID, key: req.Key}
	window, exists := r.open[key]
	if !exists {
		window = &debounceWindow{key: key, open: true, firstAt: now}
		r.open[key] = window
	}
	replaced := window.workflowID
	window.workflowID = req.WorkflowID
	window.startAt = now.Add(req.Wait)
	if limit := window.firstAt.Add(req.MaxWait); limit.Before(window.startAt) {
		window.startAt = limit
	}
	r.byID[req.WorkflowID] = window
	if replaced != "" {
		r.forgetLater(replaced)
	}
	return DebounceWaits, replaced, nil
}

func (w *debounceWindow) stateOf(workflowID string) DebounceState {
	switch {
	case w.workflowID != workflowID:
		return DebounceJoined
	case w.open:
		return DebounceWaits
	default:
		return DebounceReady
	}
}

// Leave closes the window in which the workflow waits.
func (r *MemoryDebounceRepository) Leave(_, workflowID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	window, known := r.byID[workflowID]
	if !known || window.stateOf(workflowID) != DebounceWaits {
		return false, nil
	}
	r.close(window)
	return true, nil
}

// Close closes the windows whose time has come and returns their workflows.
func (r *MemoryDebounceRepository) Close(_ string) ([]DebouncedWorkflow, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var closed []DebouncedWorkflow
	for key, window := range r.open {
		if window.startAt.After(now) {
			continue
		}
		r.close(window)
		closed = append(closed, DebouncedWorkflow{WorkflowID: window.workflowID, SchemaID: key.schemaID})
		if len(closed) == MaxClosedWindows {
			break
		}
	}
	return closed, nil
}

// AnyOpen reports whether some window is open.
func (r *MemoryDebounceRepository) AnyOpen() (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.open) > 0, nil
}

// JoinedInto returns the workflow that runs in the place of this one.
func (r *MemoryDebounceRepository) JoinedInto(workflowID string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if window, known := r.byID[workflowID]; known && window.workflowID != workflowID {
		return window.workflowID, nil
	}
	return "", nil
}

func (r *MemoryDebounceRepository) close(window *debounceWindow) {
	window.open = false
	delete(r.open, window.key)
	r.forgetLater(window.workflowID)
}

func (r *MemoryDebounceRepository) forgetLater(workflowID string) {
	r.closed = append(r.closed, workflowID)
	if len(r.closed) > maxClosedDebounces {
		delete(r.byID, r.closed[0])
		r.closed = r.closed[1:]
	}
}
