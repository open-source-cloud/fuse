package concurrency

import "sync"

// Manager enforces the concurrency limits of functions in this process. The limits of workflows are
// counted across replicas by repositories.SlotRepository (ADR-0084).
type Manager struct {
	mu        sync.Mutex
	functions map[string]*Semaphore // functionID -> semaphore
}

// NewManager creates a new concurrency manager
func NewManager() *Manager {
	return &Manager{
		functions: make(map[string]*Semaphore),
	}
}

// AcquireFunction acquires a concurrency slot for a function execution.
// Blocks until a slot is available. Returns a release function.
func (m *Manager) AcquireFunction(functionID string, limit int) func() {
	sem := m.getOrCreate(m.functions, functionID, limit)
	return sem.Acquire()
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
