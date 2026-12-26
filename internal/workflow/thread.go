package workflow

import (
	"cmp"
	"maps"
	"slices"
	"sync"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// ThreadRunning thread running state
	ThreadRunning State = "running"
	// ThreadFinished thread finished state
	ThreadFinished State = "finished"
)

// maxThreadID is the highest thread that an ExecID can name: it has 12 bits for it.
const maxThreadID = 0xFFF

type (
	threads struct {
		threads map[uint16]*thread
		mu      *sync.RWMutex
		// lastDynamic is the last ID that AllocateDynamicID gave.
		lastDynamic uint16
	}

	thread struct {
		id            uint16
		currentExecID workflow.ExecID
		state         State
		// iterationOutputs is set on the thread of a ForEach iteration: the node outputs of that
		// iteration by node ID, which other iterations running at the same time must not see.
		iterationOutputs map[string]any
	}
)

func newThreads() *threads {
	return &threads{
		threads: make(map[uint16]*thread),
		mu:      &sync.RWMutex{},
	}
}

func newThread(id uint16, execID workflow.ExecID) *thread {
	return &thread{
		id:            id,
		currentExecID: execID,
		state:         ThreadRunning,
	}
}

func (t *threads) New(threadID uint16, execID workflow.ExecID) *thread {
	t.mu.Lock()
	defer t.mu.Unlock()
	createdThread := newThread(threadID, execID)
	t.threads[threadID] = createdThread
	return createdThread
}

// AllocateDynamicID returns an ID above lastStatic, the highest one of the graph, that no thread has,
// for a thread that starts at run time, such as a ForEach iteration. The ID of a removed thread is given
// again only after all the others. It returns false when every ID is taken.
func (t *threads) AllocateDynamicID(lastStatic uint16) (uint16, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	candidate := max(t.lastDynamic, lastStatic)
	for range maxThreadID - int(lastStatic) {
		if candidate == maxThreadID {
			candidate = lastStatic
		}
		candidate++
		if _, exists := t.threads[candidate]; !exists {
			t.lastDynamic = candidate
			return candidate, true
		}
	}
	return 0, false
}

// Remove forgets a thread that ended and that nothing follows.
func (t *threads) Remove(threadID uint16) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.threads, threadID)
}

func (t *threads) Get(threadID uint16) *thread {
	t.mu.RLock()
	defer t.mu.RUnlock()
	thread, exists := t.threads[threadID]
	if !exists {
		return nil
	}
	return thread
}

// AllFinished returns true if all threads have reached the ThreadFinished state.
// Returns true for an empty thread map (no threads = nothing pending).
func (t *threads) AllFinished() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, th := range t.threads {
		if th.state != ThreadFinished {
			return false
		}
	}
	return true
}

// All returns the threads ordered by ID.
func (t *threads) All() []*thread {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return slices.SortedFunc(maps.Values(t.threads), func(a, b *thread) int { return cmp.Compare(a.id, b.id) })
}

func (t *thread) ID() uint16 {
	return t.id
}

func (t *thread) CurrentExecID() workflow.ExecID {
	return t.currentExecID
}

func (t *thread) SetCurrentExecID(execID workflow.ExecID) {
	t.currentExecID = execID
}

func (t *thread) State() State {
	return t.state
}

func (t *thread) SetState(state State) {
	t.state = state
}

// isIteration reports whether the thread runs one iteration of a ForEach loop.
func (t *thread) isIteration() bool {
	return t.iterationOutputs != nil
}
