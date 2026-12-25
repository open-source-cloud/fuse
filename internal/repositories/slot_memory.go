package repositories

import (
	"slices"
	"sync"
	"time"
)

type slotGroupKey struct{ schemaID, key string }

type slotGroup struct {
	active  map[string]struct{}
	waiting []waitingWorkflow // in the order of their turns
}

type waitingWorkflow struct {
	id     string
	turnAt time.Time
}

// MemorySlotRepository is the SlotRepository of an engine without a database.
type MemorySlotRepository struct {
	mu     sync.Mutex
	now    func() time.Time
	groups map[slotGroupKey]*slotGroup
	byID   map[string]slotGroupKey
}

// NewMemorySlotRepository creates an empty MemorySlotRepository.
func NewMemorySlotRepository() *MemorySlotRepository {
	return &MemorySlotRepository{now: time.Now, groups: make(map[slotGroupKey]*slotGroup), byID: make(map[string]slotGroupKey)}
}

// Acquire gives the workflow a slot or puts it in the queue.
func (r *MemorySlotRepository) Acquire(req SlotRequest) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if key, known := r.byID[req.WorkflowID]; known {
		_, active := r.groups[key].active[req.WorkflowID]
		return active, nil
	}
	group := r.join(req)
	if len(group.active) < req.Limit && len(group.waiting) == 0 {
		group.active[req.WorkflowID] = struct{}{}
		return true, nil
	}
	turnAt := r.now().Add(-time.Duration(req.Priority) * time.Minute)
	at := len(group.waiting)
	for at > 0 && group.waiting[at-1].turnAt.After(turnAt) {
		at--
	}
	group.waiting = slices.Insert(group.waiting, at, waitingWorkflow{id: req.WorkflowID, turnAt: turnAt})
	return false, nil
}

// Take gives the workflow a slot without waiting.
func (r *MemorySlotRepository) Take(req SlotRequest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.leave(req.WorkflowID)
	r.join(req).active[req.WorkflowID] = struct{}{}
	return nil
}

// Release frees the slot of a workflow, or takes it out of the queue.
func (r *MemorySlotRepository) Release(workflowID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.leave(workflowID)
	return nil
}

// Leave takes a waiting workflow out of the queue.
func (r *MemorySlotRepository) Leave(_, workflowID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key, known := r.byID[workflowID]
	if !known || !slices.ContainsFunc(r.groups[key].waiting, isWorkflow(workflowID)) {
		return false, nil
	}
	r.leave(workflowID)
	return true, nil
}

// SchemasWaiting returns the schemas that have workflows in a queue.
func (r *MemorySlotRepository) SchemasWaiting() ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var schemas []string
	for key, group := range r.groups {
		if len(group.waiting) > 0 && !slices.Contains(schemas, key.schemaID) {
			schemas = append(schemas, key.schemaID)
		}
	}
	return schemas, nil
}

// Admit gives the free slots of a schema to the workflows whose turn it is.
func (r *MemorySlotRepository) Admit(_, schemaID string, limit int) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var admitted []string
	for key, group := range r.groups {
		if key.schemaID != schemaID {
			continue
		}
		free := len(group.waiting)
		if limit > 0 {
			free = min(free, max(limit-len(group.active), 0))
		}
		for _, next := range group.waiting[:free] {
			group.active[next.id] = struct{}{}
			admitted = append(admitted, next.id)
		}
		group.waiting = slices.Delete(group.waiting, 0, free)
	}
	return admitted, nil
}

func isWorkflow(id string) func(waitingWorkflow) bool {
	return func(w waitingWorkflow) bool { return w.id == id }
}

func (r *MemorySlotRepository) join(req SlotRequest) *slotGroup {
	key := slotGroupKey{schemaID: req.SchemaID, key: req.Key}
	group, exists := r.groups[key]
	if !exists {
		group = &slotGroup{active: make(map[string]struct{})}
		r.groups[key] = group
	}
	r.byID[req.WorkflowID] = key
	return group
}

func (r *MemorySlotRepository) leave(workflowID string) {
	key, known := r.byID[workflowID]
	if !known {
		return
	}
	delete(r.byID, workflowID)
	group := r.groups[key]
	delete(group.active, workflowID)
	group.waiting = slices.DeleteFunc(group.waiting, isWorkflow(workflowID))
	if len(group.active) == 0 && len(group.waiting) == 0 {
		delete(r.groups, key)
	}
}
