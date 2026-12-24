package repositories

import (
	"sort"
	"sync"

	workflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// MemoryAwakeableRepository is an in-memory implementation of AwakeableRepository
type MemoryAwakeableRepository struct {
	mu         sync.RWMutex
	awakeables map[string]*workflow.Awakeable
}

// NewMemoryAwakeableRepository creates a new MemoryAwakeableRepository
func NewMemoryAwakeableRepository() *MemoryAwakeableRepository {
	return &MemoryAwakeableRepository{
		awakeables: make(map[string]*workflow.Awakeable),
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
	var result []*workflow.Awakeable
	for _, a := range r.awakeables {
		if a.WorkflowID.String() == workflowID && a.Status == workflow.AwakeablePending {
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
	return result, nil
}

// Resolve resolves an awakeable with the given result data
func (r *MemoryAwakeableRepository) Resolve(id string, result map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	awakeable, exists := r.awakeables[id]
	if !exists || awakeable.Status != workflow.AwakeablePending {
		return ErrAwakeableNotFound
	}
	awakeable.Status = workflow.AwakeableResolved
	awakeable.Result = result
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
