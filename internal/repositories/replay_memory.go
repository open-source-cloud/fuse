package repositories

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// memoryItemsPage is how many executions FindSources reads at a time.
const memoryItemsPage = 1000

// MemoryReplayRepository is an in-memory implementation of ReplayRepository. It does not know the
// version an execution started with, nor when.
type MemoryReplayRepository struct {
	workflows WorkflowRepository
	journals  JournalRepository

	mu      sync.Mutex
	sources map[string]string
	batches []*memoryReplayBatch
}

type memoryReplayBatch struct {
	ReplayBatch
	items []ReplayItem
}

// NewMemoryReplayRepository creates a new in-memory ReplayRepository.
func NewMemoryReplayRepository(workflows WorkflowRepository, journals JournalRepository) ReplayRepository {
	return &MemoryReplayRepository{workflows: workflows, journals: journals, sources: map[string]string{}}
}

// Create saves a new execution with the journal it starts from.
func (m *MemoryReplayRepository) Create(wf *workflow.Workflow, sourceID string, _ int, entries []workflow.JournalEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.workflows.Create(wf); err != nil {
		return err
	}
	m.sources[wf.ID().String()] = sourceID
	return m.journals.Append(wf.ID().String(), entries...)
}

// FindSource returns the execution that a workflow replays, or "".
func (m *MemoryReplayRepository) FindSource(workflowID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sources[workflowID], nil
}

// SchemaVersion always returns 0: the version is not known.
func (m *MemoryReplayRepository) SchemaVersion(string) (int, error) { return 0, nil }

// FindSources returns executions to replay. It refuses time bounds, because the start of an
// execution is not recorded.
func (m *MemoryReplayRepository) FindSources(filter ReplaySourceFilter, limit int) ([]string, error) {
	if !filter.From.IsZero() || !filter.To.IsZero() {
		return nil, fmt.Errorf("%w: from and to need a database", workflow.ErrReplayInvalid)
	}
	var ids []string
	for page := 1; ; page++ {
		found, err := m.workflows.FindExecutions(ExecutionListFilter{
			SchemaID: filter.SchemaID, Status: filter.Status, Page: page, Size: memoryItemsPage,
		})
		if err != nil {
			return nil, err
		}
		for _, item := range found.Items {
			source, _ := m.FindSource(item.WorkflowID)
			ref, _ := m.workflows.FindSubWorkflowRef(item.WorkflowID)
			if source != "" || ref != nil || !workflow.State(item.State).IsTerminal() {
				continue
			}
			if ids = append(ids, item.WorkflowID); len(ids) == limit {
				return ids, nil
			}
		}
		if page >= found.LastPage {
			return ids, nil
		}
	}
}

// CreateBatch saves a batch with its executions.
func (m *MemoryReplayRepository) CreateBatch(batch ReplayBatch, sourceIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	batch.State = ReplayBatchRunning
	b := &memoryReplayBatch{ReplayBatch: batch}
	for i, id := range sourceIDs {
		b.items = append(b.items, ReplayItem{Position: i + 1, SourceWorkflowID: id, State: ReplayItemPending})
	}
	m.batches = append(m.batches, b)
	return nil
}

func (m *MemoryReplayRepository) find(batchID string) *memoryReplayBatch {
	i := slices.IndexFunc(m.batches, func(b *memoryReplayBatch) bool { return b.ID == batchID })
	if i < 0 {
		return nil
	}
	return m.batches[i]
}

// withState fills in the state of the replay of an item.
func (m *MemoryReplayRepository) withState(item ReplayItem) ReplayItem {
	if wf, err := m.workflows.Get(item.WorkflowID); err == nil {
		item.WorkflowState = wf.State().String()
	}
	return item
}

// FindBatch returns a batch and how many of its items are in each state.
func (m *MemoryReplayRepository) FindBatch(batchID string) (*ReplayBatch, []ReplayBatchCount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.find(batchID)
	if b == nil {
		return nil, nil, ErrReplayBatchNotFound
	}
	var counts []ReplayBatchCount
	for _, item := range b.items {
		item = m.withState(item)
		i := slices.IndexFunc(counts, func(c ReplayBatchCount) bool {
			return c.State == item.State && c.WorkflowState == item.WorkflowState
		})
		if i < 0 {
			counts = append(counts, ReplayBatchCount{State: item.State, WorkflowState: item.WorkflowState})
			i = len(counts) - 1
		}
		counts[i].Items++
	}
	batch := b.ReplayBatch
	return &batch, counts, nil
}

// FindBatchItems returns a page of items.
func (m *MemoryReplayRepository) FindBatchItems(batchID string, after, limit int) ([]ReplayItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.find(batchID)
	if b == nil {
		return nil, nil
	}
	var items []ReplayItem
	for _, item := range b.items {
		if item.Position > after && len(items) < limit {
			items = append(items, m.withState(item))
		}
	}
	return items, nil
}

// FindRunningBatches returns the batches that did not end.
func (m *MemoryReplayRepository) FindRunningBatches() ([]ReplayBatch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var running []ReplayBatch
	for _, b := range m.batches {
		if b.State == ReplayBatchRunning {
			running = append(running, b.ReplayBatch)
		}
	}
	return running, nil
}

// ClaimItems takes items to start.
func (m *MemoryReplayRepository) ClaimItems(batchID string, maxRunning int) ([]ReplayItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.find(batchID)
	if b == nil || b.State != ReplayBatchRunning {
		return nil, nil
	}
	active := 0
	for _, item := range b.items {
		state := workflow.State(m.withState(item).WorkflowState)
		if item.State == ReplayItemClaimed || item.State == ReplayItemStarted && state != "" && !state.IsTerminal() {
			active++
		}
	}
	var claimed []ReplayItem
	for i := range b.items {
		if b.items[i].State == ReplayItemPending && active+len(claimed) < maxRunning {
			b.items[i].State = ReplayItemClaimed
			b.items[i].WorkflowID = uuid.NewString()
			claimed = append(claimed, b.items[i])
		}
	}
	if active+len(claimed) == 0 {
		b.end(ReplayBatchFinished)
	}
	return claimed, nil
}

func (b *memoryReplayBatch) end(state ReplayBatchState) {
	now := time.Now()
	b.State, b.EndedAt = state, &now
}

// EndItem records what became of a claimed item.
func (m *MemoryReplayRepository) EndItem(batchID string, position int, state ReplayItemState, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b := m.find(batchID); b != nil && b.items[position-1].State == ReplayItemClaimed {
		b.items[position-1].State = state
		b.items[position-1].Reason = ReplayReason(reason)
	}
	return nil
}

// CancelBatch stops a running batch.
func (m *MemoryReplayRepository) CancelBatch(batchID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.find(batchID)
	if b == nil || b.State != ReplayBatchRunning {
		return false, nil
	}
	b.end(ReplayBatchCancelled)
	for i := range b.items {
		if b.items[i].State == ReplayItemPending {
			b.items[i].State = ReplayItemCancelled
		}
	}
	return true, nil
}
