package repositories

import (
	"slices"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/runend"
)

// MemoryRunEndRepository is the in-memory RunEndRepository.
type MemoryRunEndRepository struct {
	mu   sync.RWMutex
	ends map[string][]*runend.End
}

// compile-time assertion.
var _ RunEndRepository = (*MemoryRunEndRepository)(nil)

// NewMemoryRunEndRepository creates a new in-memory RunEndRepository.
func NewMemoryRunEndRepository() *MemoryRunEndRepository {
	return &MemoryRunEndRepository{ends: make(map[string][]*runend.End)}
}

// Create stores a copy of the ending, unless it is already there.
func (r *MemoryRunEndRepository) Create(end *runend.End) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := end.WorkflowID.String()
	for _, e := range r.ends[id] {
		if e.Sequence == end.Sequence {
			return false, nil
		}
	}
	r.ends[id] = append(r.ends[id], end.Clone())
	return true, nil
}

// FindByWorkflow returns copies of the endings of a run.
func (r *MemoryRunEndRepository) FindByWorkflow(workflowID string) ([]*runend.End, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ends := make([]*runend.End, 0, len(r.ends[workflowID]))
	for _, e := range r.ends[workflowID] {
		ends = append(ends, e.Clone())
	}
	return ends, nil
}

// FindPending returns the notices that still have to be sent.
func (r *MemoryRunEndRepository) FindPending(limit int) ([]runend.PendingNotice, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	pending := make([]runend.PendingNotice, 0)
	for _, ends := range r.ends {
		for _, e := range ends {
			for _, n := range e.Notices {
				if n.Status == runend.StatusPending {
					pending = append(pending, runend.PendingNotice{Key: e.Key(n), NextAttemptAt: n.NextAttemptAt})
				}
			}
		}
	}
	slices.SortFunc(pending, func(a, b runend.PendingNotice) int { return a.NextAttemptAt.Compare(b.NextAttemptAt) })
	return pending[:min(limit, len(pending))], nil
}

// Claim takes a due notice.
func (r *MemoryRunEndRepository) Claim(key runend.Key, now, until time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.notice(key)
	if n == nil || n.Status != runend.StatusPending || n.NextAttemptAt.After(now) {
		return false, nil
	}
	n.Attempts++
	n.NextAttemptAt = until
	return true, nil
}

// Update stores the outcome of an attempt.
func (r *MemoryRunEndRepository) Update(key runend.Key, updated runend.Notice) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := r.notice(key); n != nil {
		n.Status, n.NextAttemptAt, n.SentAt, n.Error = updated.Status, updated.NextAttemptAt, updated.SentAt, updated.Error
	}
	return nil
}

func (r *MemoryRunEndRepository) notice(key runend.Key) *runend.Notice {
	for _, e := range r.ends[key.WorkflowID.String()] {
		if e.Sequence == key.Sequence {
			return e.NoticeAt(key.Source, key.Position)
		}
	}
	return nil
}
