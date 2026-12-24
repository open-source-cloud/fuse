package repositories

import (
	"slices"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/failure"
)

// MemoryFailureRepository is the in-memory FailureRepository.
type MemoryFailureRepository struct {
	mu       sync.RWMutex
	failures map[string]*failure.Failure
}

// compile-time assertion.
var _ FailureRepository = (*MemoryFailureRepository)(nil)

// NewMemoryFailureRepository creates a new in-memory FailureRepository.
func NewMemoryFailureRepository() *MemoryFailureRepository {
	return &MemoryFailureRepository{failures: make(map[string]*failure.Failure)}
}

// Create stores a copy of the failure, unless the workflow already has one.
func (r *MemoryFailureRepository) Create(f *failure.Failure) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.failures[f.WorkflowID.String()]; exists {
		return false, nil
	}
	r.failures[f.WorkflowID.String()] = f.Clone()
	return true, nil
}

// FindByWorkflow returns a copy of the failure of a workflow.
func (r *MemoryFailureRepository) FindByWorkflow(workflowID string) (*failure.Failure, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	f, exists := r.failures[workflowID]
	if !exists {
		return nil, ErrFailureNotFound
	}
	return f.Clone(), nil
}

// FindPending returns the notices that still have to be sent.
func (r *MemoryFailureRepository) FindPending(limit int) ([]failure.PendingNotice, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	pending := make([]failure.PendingNotice, 0)
	for _, f := range r.failures {
		for _, n := range f.Notices {
			if n.Status == failure.StatusPending {
				pending = append(pending, failure.PendingNotice{WorkflowID: f.WorkflowID, Position: n.Position, NextAttemptAt: n.NextAttemptAt})
			}
		}
	}
	slices.SortFunc(pending, func(a, b failure.PendingNotice) int { return a.NextAttemptAt.Compare(b.NextAttemptAt) })
	return pending[:min(limit, len(pending))], nil
}

// Claim takes a due notice.
func (r *MemoryFailureRepository) Claim(workflowID string, position int, now, until time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.notice(workflowID, position)
	if n == nil || n.Status != failure.StatusPending || n.NextAttemptAt.After(now) {
		return false, nil
	}
	n.Attempts++
	n.NextAttemptAt = until
	return true, nil
}

// Update stores the outcome of an attempt.
func (r *MemoryFailureRepository) Update(workflowID string, updated failure.Notice) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := r.notice(workflowID, updated.Position); n != nil {
		n.Status, n.NextAttemptAt, n.SentAt, n.Error = updated.Status, updated.NextAttemptAt, updated.SentAt, updated.Error
	}
	return nil
}

func (r *MemoryFailureRepository) notice(workflowID string, position int) *failure.Notice {
	f, exists := r.failures[workflowID]
	if !exists {
		return nil
	}
	return f.NoticeAt(position)
}
