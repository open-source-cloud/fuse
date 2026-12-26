package repositories

import (
	"slices"
	"sort"
	"sync"
	"time"

	workflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// MemoryAwakeableRepository is an in-memory implementation of AwakeableRepository
type MemoryAwakeableRepository struct {
	mu         sync.RWMutex
	awakeables map[string]*workflow.Awakeable
	resolvedBy map[string]string // by awakeable ID
}

// NewMemoryAwakeableRepository creates a new MemoryAwakeableRepository
func NewMemoryAwakeableRepository() *MemoryAwakeableRepository {
	return &MemoryAwakeableRepository{
		awakeables: make(map[string]*workflow.Awakeable),
		resolvedBy: make(map[string]string),
	}
}

// Save stores an awakeable
func (r *MemoryAwakeableRepository) Save(awakeable *workflow.Awakeable) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.awakeables[awakeable.ID] = awakeable
	return nil
}

// FindByID retrieves an awakeable by its ID
func (r *MemoryAwakeableRepository) FindByID(id string) (*workflow.Awakeable, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	awakeable, exists := r.awakeables[id]
	if !exists {
		return nil, ErrAwakeableNotFound
	}
	found := *awakeable
	return &found, nil
}

// FindPending retrieves all pending awakeables for a given workflow
func (r *MemoryAwakeableRepository) FindPending(workflowID string) ([]*workflow.Awakeable, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.find(func(a *workflow.Awakeable) bool {
		return a.WorkflowID.String() == workflowID && a.Status == workflow.AwakeablePending
	}), nil
}

// FindWaiting returns the awakeables with a key that can still be resolved. A workflow closes its own
// when it ends.
func (r *MemoryAwakeableRepository) FindWaiting(environment, key string) ([]*workflow.Awakeable, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	now := time.Now()
	found := r.find(func(a *workflow.Awakeable) bool {
		return a.Key == key && a.Environment == environment && a.Status == workflow.AwakeablePending &&
			(a.DeadlineAt.IsZero() || a.DeadlineAt.After(now))
	})
	slices.Reverse(found)
	return found, nil
}

// FindResolvedBy returns the awakeables with a key that resolvedBy resolved
func (r *MemoryAwakeableRepository) FindResolvedBy(environment, key, resolvedBy string) ([]*workflow.Awakeable, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := r.find(func(a *workflow.Awakeable) bool {
		return a.Key == key && a.Environment == environment && r.resolvedBy[a.ID] == resolvedBy
	})
	slices.Reverse(found)
	return found, nil
}

// find returns copies of the awakeables that match, oldest first.
func (r *MemoryAwakeableRepository) find(match func(*workflow.Awakeable) bool) []*workflow.Awakeable {
	var result []*workflow.Awakeable
	for _, a := range r.awakeables {
		if match(a) {
			found := *a
			result = append(result, &found)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if !result[i].CreatedAt.Equal(result[j].CreatedAt) {
			return result[i].CreatedAt.Before(result[j].CreatedAt)
		}
		return result[i].ID < result[j].ID
	})
	return result
}

// Resolve resolves an awakeable with the given result data
func (r *MemoryAwakeableRepository) Resolve(id string, result map[string]any, resolvedBy string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	awakeable, exists := r.awakeables[id]
	if !exists || awakeable.Status != workflow.AwakeablePending {
		return ErrAwakeableNotFound
	}
	awakeable.Status = workflow.AwakeableResolved
	awakeable.Result = result
	if resolvedBy != "" {
		r.resolvedBy[id] = resolvedBy
	}
	return nil
}

// Close ends a pending awakeable without a result
func (r *MemoryAwakeableRepository) Close(id string, status workflow.AwakeableStatus) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	awakeable, exists := r.awakeables[id]
	if !exists || awakeable.Status != workflow.AwakeablePending {
		return ErrAwakeableNotFound
	}
	awakeable.Status = status
	return nil
}
