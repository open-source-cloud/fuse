package repositories

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/testset"
)

// MemoryTestSetRepository is the in-memory TestSetRepository.
type MemoryTestSetRepository struct {
	mu   sync.RWMutex
	sets map[string]*memoryTestSet
	runs map[string]*memoryTestRun
}

type memoryTestSet struct {
	set      testset.TestSet
	examples []testset.ExampleRef
}

type memoryTestRun struct {
	run       testset.Run
	owner     string
	heartbeat time.Time
	results   []testset.Result
	order     int
}

// compile-time assertion.
var _ TestSetRepository = (*MemoryTestSetRepository)(nil)

// NewMemoryTestSetRepository creates a new in-memory TestSetRepository.
func NewMemoryTestSetRepository() *MemoryTestSetRepository {
	return &MemoryTestSetRepository{sets: map[string]*memoryTestSet{}, runs: map[string]*memoryTestRun{}}
}

// SaveSet creates or replaces a test set and its checks.
func (r *MemoryTestSetRepository) SaveSet(s *testset.TestSet) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	saved := copySet(s)
	saved.CreatedAt = s.UpdatedAt
	if existing := r.sets[s.ID]; existing != nil {
		saved.CreatedAt = existing.set.CreatedAt
		existing.set = *saved
		return nil
	}
	r.sets[s.ID] = &memoryTestSet{set: *saved}
	return nil
}

// copySet copies what a database keeps. The mocks are in the object store.
func copySet(s *testset.TestSet) *testset.TestSet {
	out := *s
	out.Checks, out.Mocks = slices.Clone(s.Checks), nil
	return &out
}

// FindSet returns a test set.
func (r *MemoryTestSetRepository) FindSet(id string) (*testset.TestSet, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if s := r.sets[id]; s != nil {
		return copySet(&s.set), nil
	}
	return nil, testset.ErrNotFound
}

// ListSets returns every test set by id.
func (r *MemoryTestSetRepository) ListSets() ([]*testset.TestSet, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := make([]*testset.TestSet, 0, len(r.sets))
	for _, s := range r.sets {
		list = append(list, copySet(&s.set))
	}
	slices.SortFunc(list, func(a, b *testset.TestSet) int { return cmp.Compare(a.ID, b.ID) })
	return list, nil
}

// DeleteSet deletes a test set with its examples and runs.
func (r *MemoryTestSetRepository) DeleteSet(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sets[id] == nil {
		return testset.ErrNotFound
	}
	delete(r.sets, id)
	for runID, run := range r.runs {
		if run.run.TestSetID == id {
			delete(r.runs, runID)
		}
	}
	return nil
}

// SaveExamples adds examples or replaces the ones with the same id.
func (r *MemoryTestSetRepository) SaveExamples(setID string, examples []testset.ExampleRef) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.sets[setID]
	if s == nil {
		return testset.ErrNotFound
	}
	for _, e := range examples {
		if i := s.find(e.ID); i >= 0 {
			s.examples[i] = e
		} else {
			s.examples = append(s.examples, e)
		}
	}
	return nil
}

func (s *memoryTestSet) find(exampleID string) int {
	return slices.IndexFunc(s.examples, func(e testset.ExampleRef) bool { return e.ID == exampleID })
}

// ListExamples returns the examples in the order they were added.
func (r *MemoryTestSetRepository) ListExamples(setID string) ([]testset.ExampleRef, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if s := r.sets[setID]; s != nil {
		return slices.Clone(s.examples), nil
	}
	return nil, nil
}

// DeleteExample deletes an example.
func (r *MemoryTestSetRepository) DeleteExample(setID, exampleID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.sets[setID]
	if s == nil {
		return testset.ErrNotFound
	}
	i := s.find(exampleID)
	if i < 0 {
		return testset.ErrNotFound
	}
	s.examples = slices.Delete(s.examples, i, i+1)
	return nil
}

// CreateRun stores a run, with a pending result for each example.
func (r *MemoryTestSetRepository) CreateRun(run *testset.Run, examples []testset.ExampleRef) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sets[run.TestSetID] == nil {
		return testset.ErrNotFound
	}
	saved := &memoryTestRun{run: *run, order: len(r.runs)}
	for i, e := range examples {
		saved.results = append(saved.results, testset.Result{Position: i, Example: e, Status: testset.ResultPending})
	}
	r.runs[run.ID] = saved
	return nil
}

// FindRun returns a run.
func (r *MemoryTestSetRepository) FindRun(id string) (*testset.Run, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if run := r.runs[id]; run != nil {
		out := run.run
		return &out, nil
	}
	return nil, testset.ErrNotFound
}

// ListRuns returns the runs of a test set, newest first.
func (r *MemoryTestSetRepository) ListRuns(setID string) ([]*testset.Run, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := make([]*memoryTestRun, 0)
	for _, run := range r.runs {
		if run.run.TestSetID == setID {
			found = append(found, run)
		}
	}
	slices.SortFunc(found, func(a, b *memoryTestRun) int {
		return cmp.Or(b.run.CreatedAt.Compare(a.run.CreatedAt), cmp.Compare(b.order, a.order))
	})
	list := make([]*testset.Run, 0, len(found))
	for _, run := range found {
		out := run.run
		list = append(list, &out)
	}
	return list, nil
}

// running returns a run in progress of an owner, or of anyone when owner is empty.
func (r *MemoryTestSetRepository) running(runID, owner string) *memoryTestRun {
	run := r.runs[runID]
	if run == nil || run.run.Status != testset.RunRunning || (owner != "" && run.owner != owner) {
		return nil
	}
	return run
}

// ClaimRun makes owner the one that executes the run.
func (r *MemoryTestSetRepository) ClaimRun(runID, owner string, now, staleBefore time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run := r.running(runID, "")
	if run == nil || (run.owner != "" && !run.heartbeat.Before(staleBefore)) {
		return false, nil
	}
	run.owner, run.heartbeat = owner, now
	return true, nil
}

// Heartbeat records the owner's sign of life.
func (r *MemoryTestSetRepository) Heartbeat(runID, owner string, now time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run := r.running(runID, owner)
	if run == nil {
		return false, nil
	}
	run.heartbeat = now
	return true, nil
}

// ReleaseRun lets another owner claim the run at once.
func (r *MemoryTestSetRepository) ReleaseRun(runID, owner string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if run := r.running(runID, owner); run != nil {
		run.owner = ""
	}
	return nil
}

// UnownedRuns returns the running runs without a sign of life after staleBefore.
func (r *MemoryTestSetRepository) UnownedRuns(staleBefore time.Time) ([]string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0)
	for id, run := range r.runs {
		if run.run.Status == testset.RunRunning && (run.owner == "" || run.heartbeat.Before(staleBefore)) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// FinishRun ends a run of the owner.
func (r *MemoryTestSetRepository) FinishRun(runID, owner string, status testset.RunStatus, message string, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run := r.running(runID, owner)
	if run == nil {
		return false, nil
	}
	run.run.Status, run.run.Error, run.run.FinishedAt = status, message, &at
	return true, nil
}

// CancelRun ends a run whoever owns it.
func (r *MemoryTestSetRepository) CancelRun(runID string, at time.Time) (bool, error) {
	return r.FinishRun(runID, "", testset.RunCancelled, "", at)
}

// SaveResult stores the outcome of a pending example.
func (r *MemoryTestSetRepository) SaveResult(runID string, result *testset.Result) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run := r.runs[runID]
	if run == nil || result.Position >= len(run.results) || run.results[result.Position].Status != testset.ResultPending {
		return false, nil
	}
	saved := *result
	saved.Example = run.results[result.Position].Example
	saved.Scores = slices.Clone(result.Scores)
	run.results[result.Position] = saved
	return true, nil
}

// ListResults returns every result of a run in order.
func (r *MemoryTestSetRepository) ListResults(runID string) ([]*testset.Result, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	run := r.runs[runID]
	if run == nil {
		return nil, nil
	}
	list := make([]*testset.Result, 0, len(run.results))
	for _, result := range run.results {
		list = append(list, &result)
	}
	return list, nil
}
