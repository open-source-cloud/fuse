package concurrency

import "sync"

// Manager tracks and enforces concurrency limits across the system
type Manager struct {
	mu        sync.Mutex
	functions map[string]*Semaphore // functionID -> semaphore
	workflows map[workflowSlots]*Semaphore
}

// workflowSlots names the group of executions that share a workflow limit.
type workflowSlots struct {
	schemaID string
	key      string // value of the concurrency key, "" when there is none
}

// NewManager creates a new concurrency manager
func NewManager() *Manager {
	return &Manager{
		functions: make(map[string]*Semaphore),
		workflows: make(map[workflowSlots]*Semaphore),
	}
}

// AcquireFunction acquires a concurrency slot for a function execution.
// Blocks until a slot is available. Returns a release function.
func (m *Manager) AcquireFunction(functionID string, limit int) func() {
	sem := m.getOrCreate(m.functions, functionID, limit)
	return sem.Acquire()
}

// TryAcquireWorkflow attempts to acquire a concurrency slot for a workflow execution. The limit
// applies to each key of a schema; an empty key is a group like any other.
// Returns a release function and true if a slot is immediately available.
// Returns nil, false if no slot is available (caller should retry later).
func (m *Manager) TryAcquireWorkflow(schemaID, key string, limit int) (func(), bool) {
	slots := workflowSlots{schemaID: schemaID, key: key}
	m.mu.Lock()
	defer m.mu.Unlock()
	sem, exists := m.workflows[slots]
	if !exists {
		sem = NewSemaphore(limit)
	}
	release, ok := sem.TryAcquire()
	if !ok {
		return nil, false
	}
	m.workflows[slots] = sem
	return func() { m.releaseWorkflow(slots, sem, release) }, true
}

// releaseWorkflow forgets a group with no executions left, because keys such as customer IDs
// have no upper bound.
func (m *Manager) releaseWorkflow(slots workflowSlots, sem *Semaphore, release func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	release()
	if sem.Active() == 0 {
		delete(m.workflows, slots)
	}
}

func (m *Manager) getOrCreate(store map[string]*Semaphore, key string, limit int) *Semaphore {
	m.mu.Lock()
	defer m.mu.Unlock()
	sem, exists := store[key]
	if !exists {
		sem = NewSemaphore(limit)
		store[key] = sem
	}
	return sem
}
