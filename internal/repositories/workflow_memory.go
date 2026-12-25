package repositories

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/workflow"
)

// MemoryWorkflowRepository is the default implementation of the WorkflowRepository interface (in-memory)
type MemoryWorkflowRepository struct {
	WorkflowRepository
	mu              sync.RWMutex
	workflows       map[string]*workflow.Workflow
	subWorkflowRefs map[string]*workflow.SubWorkflowRef // childID -> ref
	parentChildren  map[string][]string                 // parentID -> []childID
	snapshotRefs    map[string]string                   // workflowID -> snapshot ref
	savedAt         map[string]savedTimes               // workflowID -> first and last save
}

// savedTimes stands in for the created_at and updated_at columns of the database drivers.
type savedTimes struct {
	created time.Time
	updated time.Time
}

// NewMemoryWorkflowRepository creates a new in-memory WorkflowRepository repository
func NewMemoryWorkflowRepository() WorkflowRepository {
	return &MemoryWorkflowRepository{
		workflows:       make(map[string]*workflow.Workflow),
		subWorkflowRefs: make(map[string]*workflow.SubWorkflowRef),
		parentChildren:  make(map[string][]string),
		snapshotRefs:    make(map[string]string),
		savedAt:         make(map[string]savedTimes),
	}
}

// Exists checks if a workflow exists in the repository
func (m *MemoryWorkflowRepository) Exists(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.workflows[id]
	return ok
}

// Get retrieves a workflow from the repository
func (m *MemoryWorkflowRepository) Get(id string) (*workflow.Workflow, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	workflow, ok := m.workflows[id]
	if !ok {
		return nil, fmt.Errorf("workflow %s: %w", id, ErrWorkflowNotFound)
	}
	return workflow, nil
}

// Save stores a workflow in the repository
func (m *MemoryWorkflowRepository) Save(workflow *workflow.Workflow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.put(workflow)
	return nil
}

// put stores a workflow and notes when. The caller holds the lock.
func (m *MemoryWorkflowRepository) put(workflow *workflow.Workflow) {
	id := workflow.ID().String()
	now := time.Now().UTC()
	times, exists := m.savedAt[id]
	if !exists {
		times.created = now
	}
	times.updated = now
	m.savedAt[id] = times
	m.workflows[id] = workflow
}

// Create saves a new workflow, or returns ErrWorkflowExists when the id is taken
func (m *MemoryWorkflowRepository) Create(workflow *workflow.Workflow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := workflow.ID().String()
	if _, exists := m.workflows[id]; exists {
		return ErrWorkflowExists
	}
	m.put(workflow)
	return nil
}

// FindByState returns workflow IDs for workflows in any of the given states
func (m *MemoryWorkflowRepository) FindByState(states ...workflow.State) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var ids []string
	for id, wf := range m.workflows {
		for _, state := range states {
			if wf.State() == state {
				ids = append(ids, id)
				break
			}
		}
	}
	return ids, nil
}

// SaveSubWorkflowRef stores a parent-child workflow relationship
func (m *MemoryWorkflowRepository) SaveSubWorkflowRef(ref *workflow.SubWorkflowRef) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	childID := ref.ChildWorkflowID.String()
	parentID := ref.ParentWorkflowID.String()
	m.subWorkflowRefs[childID] = ref
	m.parentChildren[parentID] = append(m.parentChildren[parentID], childID)
	return nil
}

// FindSubWorkflowRef finds a sub-workflow reference by child workflow ID
func (m *MemoryWorkflowRepository) FindSubWorkflowRef(childID string) (*workflow.SubWorkflowRef, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ref, exists := m.subWorkflowRefs[childID]
	if !exists {
		return nil, fmt.Errorf("%w for child %s", ErrSubWorkflowRefNotFound, childID)
	}
	return ref, nil
}

// GetSnapshotRef returns the object store key of the execution snapshot.
func (m *MemoryWorkflowRepository) GetSnapshotRef(workflowID string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshotRefs[workflowID], nil
}

// SetSnapshotRef records the object store key of the execution snapshot.
func (m *MemoryWorkflowRepository) SetSnapshotRef(workflowID string, snapshotRef string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snapshotRefs[workflowID] = snapshotRef
	return nil
}

// FindExecutions returns a paginated list of workflow executions for the given filter.
func (m *MemoryWorkflowRepository) FindExecutions(filter ExecutionListFilter) (*ExecutionListResult, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	matching := make([]ExecutionListItem, 0, len(m.workflows))
	for id, wf := range m.workflows {
		if filter.SchemaID != "" && wf.Graph().ID() != filter.SchemaID {
			continue
		}
		if filter.Status != "" && wf.State().String() != filter.Status {
			continue
		}
		times := m.savedAt[id]
		if !filter.From.IsZero() && times.created.Before(filter.From) {
			continue
		}
		if !filter.To.IsZero() && times.created.After(filter.To) {
			continue
		}
		matching = append(matching, ExecutionListItem{
			WorkflowID: id,
			SchemaID:   wf.Graph().ID(),
			State:      wf.State().String(),
			CreatedAt:  times.created,
			UpdatedAt:  times.updated,
		})
	}

	// Newest first, as the database drivers do
	sort.Slice(matching, func(i, j int) bool {
		if !matching[i].CreatedAt.Equal(matching[j].CreatedAt) {
			return matching[i].CreatedAt.After(matching[j].CreatedAt)
		}
		return matching[i].WorkflowID < matching[j].WorkflowID
	})

	total := len(matching)
	page := filter.Page
	if page < 1 {
		page = 1
	}
	size := filter.Size
	if size < 1 {
		size = 20
	}
	offset := (page - 1) * size
	if offset > total {
		offset = total
	}
	end := offset + size
	if end > total {
		end = total
	}
	lastPage := (total + size - 1) / size
	if lastPage < 1 {
		lastPage = 1
	}

	return &ExecutionListResult{
		Items:    matching[offset:end],
		Total:    total,
		Page:     page,
		Size:     size,
		LastPage: lastPage,
	}, nil
}

// FindActiveSubWorkflows finds all sub-workflow references for a parent
func (m *MemoryWorkflowRepository) FindActiveSubWorkflows(parentID string) ([]*workflow.SubWorkflowRef, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	childIDs := m.parentChildren[parentID]
	var refs []*workflow.SubWorkflowRef
	for _, childID := range childIDs {
		if ref, exists := m.subWorkflowRefs[childID]; exists {
			refs = append(refs, ref)
		}
	}
	return refs, nil
}
