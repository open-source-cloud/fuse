package repotest

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// ReplayStores holds the repositories of one database, all on the same object store.
type ReplayStores struct {
	Replays   repositories.ReplayRepository
	Retention repositories.RetentionRepository
	Graphs    repositories.GraphRepository
	Workflows repositories.WorkflowRepository
	Journal   repositories.JournalRepository
	// AgeBatch moves the times of a batch and of its claims into the past.
	AgeBatch func(t *testing.T, batchID string, age time.Duration)
	// CountRows counts the rows of a table.
	CountRows func(t *testing.T, table string) int
}

type replaySuite struct {
	ReplayStores
	objects objectstore.ObjectStore
}

// Replay checks a ReplayRepository. open empties the database and returns its repositories.
func Replay(t *testing.T, open func(t *testing.T, store objectstore.ObjectStore) ReplayStores) {
	t.Helper()
	for name, test := range map[string]func(*replaySuite, *testing.T){
		"a replay is saved with its journal":        (*replaySuite).savesReplay,
		"a replay keeps its version":                (*replaySuite).keepsVersion,
		"an execution records its version":          (*replaySuite).recordsVersion,
		"a taken ID saves nothing":                  (*replaySuite).takenID,
		"sources are ended executions of a schema":  (*replaySuite).findsSources,
		"a batch comes back as it was saved":        (*replaySuite).savesBatch,
		"no more than the limit run at a time":      (*replaySuite).limitsRunning,
		"nodes never claim the same execution":      (*replaySuite).concurrentClaims,
		"a lost claim is taken over with its ID":    (*replaySuite).takesOverClaim,
		"a cancelled batch starts nothing more":     (*replaySuite).cancels,
		"old batches go, with their input":          (*replaySuite).deletesOldBatches,
		"a deleted replay leaves no row of its own": (*replaySuite).deletesReplay,
	} {
		t.Run(name, func(t *testing.T) {
			objects := objectstore.NewMemoryObjectStore()
			test(&replaySuite{ReplayStores: open(t, objects), objects: objects}, t)
		})
	}
}

// graph saves a version of a schema and makes it the active one.
func (s *replaySuite) graph(t *testing.T, schemaID string, version int) *workflow.Graph {
	t.Helper()
	schema := mocks.SmallTestGraphSchema()
	schema.ID = schemaID
	schema.Name = fmt.Sprintf("v%d", version)
	graph, err := workflow.NewGraph(schema)
	require.NoError(t, err)
	require.NoError(t, s.Graphs.Save(graph))
	require.NoError(t, s.Graphs.SaveVersion(&workflow.SchemaVersion{
		SchemaID: schemaID, Version: version, Schema: *schema, CreatedAt: time.Now(), IsActive: true,
	}))
	return graph
}

func (s *replaySuite) execution(t *testing.T, graph *workflow.Graph, state workflow.State) string {
	t.Helper()
	wf := workflow.New(pkgwf.NewID(), graph, "staging")
	require.NoError(t, s.Workflows.Create(wf))
	wf.SetState(state)
	require.NoError(t, s.Workflows.Save(wf))
	return wf.ID().String()
}

func (s *replaySuite) replay(t *testing.T, graph *workflow.Graph, id, sourceID string) {
	t.Helper()
	wf := workflow.New(pkgwf.ID(id), graph, "staging")
	require.NoError(t, s.Replays.Create(wf, sourceID, 1, []workflow.JournalEntry{
		{Sequence: 1, Timestamp: time.Now(), Type: workflow.JournalReplayInput, Input: map[string]any{"day": "monday"}},
		{Sequence: 2, Timestamp: time.Now(), Type: workflow.JournalReplayStart, FunctionNodeID: "logic-sum"},
	}))
}

func (s *replaySuite) savesReplay(t *testing.T) {
	graph := s.graph(t, "test", 1)
	source := s.execution(t, graph, workflow.StateFinished)
	id := uuid.NewString()
	s.replay(t, graph, id, source)

	saved, err := s.Workflows.Get(id)
	require.NoError(t, err)
	assert.Equal(t, workflow.StateUntriggered, saved.State())
	assert.Equal(t, "staging", saved.Environment())
	entries, err := s.Journal.LoadAll(id)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, workflow.JournalReplayInput, entries[0].Type)
	assert.Equal(t, map[string]any{"day": "monday"}, entries[0].Input)
	assert.Equal(t, workflow.JournalReplayStart, entries[1].Type)
	assert.Equal(t, "logic-sum", entries[1].FunctionNodeID)

	found, err := s.Replays.FindSource(id)
	require.NoError(t, err)
	assert.Equal(t, source, found)
	found, err = s.Replays.FindSource(source)
	require.NoError(t, err)
	assert.Empty(t, found, "the source is not a replay")
}

func (s *replaySuite) keepsVersion(t *testing.T) {
	first := s.graph(t, "test", 1)
	source := s.execution(t, first, workflow.StateFinished)
	replay := uuid.NewString()
	s.replay(t, first, replay, source)
	s.graph(t, "test", 2)

	saved, err := s.Workflows.Get(replay)
	require.NoError(t, err)
	assert.Equal(t, "v1", saved.Schema().Name)
	saved, err = s.Workflows.Get(source)
	require.NoError(t, err)
	assert.Equal(t, "v2", saved.Schema().Name, "other executions follow the active version, as before")
}

func (s *replaySuite) recordsVersion(t *testing.T) {
	s.graph(t, "test", 1)
	id := s.execution(t, s.graph(t, "test", 2), workflow.StateFinished)
	s.graph(t, "test", 3)

	version, err := s.Replays.SchemaVersion(id)
	require.NoError(t, err)
	assert.Equal(t, 2, version)
	_, err = s.Replays.SchemaVersion("missing")
	assert.ErrorIs(t, err, repositories.ErrWorkflowNotFound)
}

func (s *replaySuite) takenID(t *testing.T) {
	graph := s.graph(t, "test", 1)
	id := s.execution(t, graph, workflow.StateFinished)
	err := s.Replays.Create(workflow.New(pkgwf.ID(id), graph, "staging"), "source", 1,
		[]workflow.JournalEntry{{Sequence: 1, Timestamp: time.Now(), Type: workflow.JournalReplayInput}})
	require.ErrorIs(t, err, repositories.ErrWorkflowExists)
	assert.Zero(t, s.CountRows(t, "execution_replays"))
	assert.Zero(t, s.CountRows(t, "journal_entries"))

	// A second request with the ID of a replay does not replace what the first one saved.
	replay := uuid.NewString()
	s.replay(t, graph, replay, id)
	err = s.Replays.Create(workflow.New(pkgwf.ID(replay), graph, "staging"), id, 1, []workflow.JournalEntry{
		{Sequence: 1, Timestamp: time.Now(), Type: workflow.JournalReplayInput, Input: map[string]any{"day": "friday"}},
	})
	require.ErrorIs(t, err, repositories.ErrWorkflowExists)
	entries, err := s.Journal.LoadAll(replay)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "monday", entries[0].Input["day"])
}

func (s *replaySuite) findsSources(t *testing.T) {
	graph := s.graph(t, "test", 1)
	finished := s.execution(t, graph, workflow.StateFinished)
	failed := s.execution(t, graph, workflow.StateError)
	s.execution(t, graph, workflow.StateRunning)
	s.execution(t, s.graph(t, "other", 1), workflow.StateFinished)
	child := s.execution(t, graph, workflow.StateFinished)
	require.NoError(t, s.Workflows.SaveSubWorkflowRef(&workflow.SubWorkflowRef{
		ParentWorkflowID: pkgwf.ID(finished), ParentExecID: pkgwf.NewExecID(0),
		ChildWorkflowID: pkgwf.ID(child), ChildSchemaID: "test",
	}))
	replay := uuid.NewString()
	s.replay(t, graph, replay, finished)
	ended := workflow.New(pkgwf.ID(replay), graph, "staging")
	ended.SetState(workflow.StateFinished)
	require.NoError(t, s.Workflows.Save(ended))

	now := time.Now()
	for name, tc := range map[string]struct {
		filter repositories.ReplaySourceFilter
		limit  int
		want   []string
	}{
		"any ended":     {repositories.ReplaySourceFilter{}, 10, []string{finished, failed}},
		"one state":     {repositories.ReplaySourceFilter{Status: "error"}, 10, []string{failed}},
		"in the period": {repositories.ReplaySourceFilter{From: now.Add(-time.Hour), To: now.Add(time.Hour)}, 10, []string{finished, failed}},
		"before it":     {repositories.ReplaySourceFilter{From: now.Add(time.Hour)}, 10, nil},
		"after it":      {repositories.ReplaySourceFilter{To: now.Add(-time.Hour)}, 10, nil},
		"up to a limit": {repositories.ReplaySourceFilter{}, 1, []string{finished}},
	} {
		tc.filter.SchemaID = "test"
		found, err := s.Replays.FindSources(tc.filter, tc.limit)
		require.NoError(t, err, name)
		assert.Equal(t, tc.want, found, name)
	}
}

func (s *replaySuite) batch(t *testing.T, sourceIDs ...string) string {
	t.Helper()
	id := uuid.NewString()
	require.NoError(t, s.Replays.CreateBatch(repositories.ReplayBatch{
		ID: id, SchemaID: "test", SchemaVersion: 1, CreatedAt: time.Now(),
		Options: workflow.ReplayOptions{
			FromNode: "logic-sum", Input: map[string]any{"rate": 0.5}, KeepResults: []string{"a", "b"},
		},
	}, sourceIDs))
	return id
}

func (s *replaySuite) claim(t *testing.T, batchID string, maxRunning int) []repositories.ReplayItem {
	t.Helper()
	items, err := s.Replays.ClaimItems(batchID, maxRunning)
	require.NoError(t, err)
	return items
}

func (s *replaySuite) find(t *testing.T, batchID string) (*repositories.ReplayBatch, []repositories.ReplayBatchCount) {
	t.Helper()
	batch, counts, err := s.Replays.FindBatch(batchID)
	require.NoError(t, err)
	return batch, counts
}

func (s *replaySuite) savesBatch(t *testing.T) {
	id := s.batch(t, "one", "two", "three")

	batch, counts := s.find(t, id)
	assert.Equal(t, "test", batch.SchemaID)
	assert.Equal(t, 1, batch.SchemaVersion)
	assert.Equal(t, repositories.ReplayBatchRunning, batch.State)
	assert.Nil(t, batch.EndedAt)
	assert.Equal(t, workflow.ReplayOptions{
		FromNode: "logic-sum", Input: map[string]any{"rate": 0.5}, KeepResults: []string{"a", "b"},
	}, batch.Options)
	assert.Equal(t, []repositories.ReplayBatchCount{{State: repositories.ReplayItemPending, Items: 3}}, counts)

	running, err := s.Replays.FindRunningBatches()
	require.NoError(t, err)
	require.Len(t, running, 1)
	assert.Equal(t, batch.Options, running[0].Options)

	items, err := s.Replays.FindBatchItems(id, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, []repositories.ReplayItem{
		{Position: 2, SourceWorkflowID: "two", State: repositories.ReplayItemPending},
	}, items)

	_, _, err = s.Replays.FindBatch("missing")
	assert.ErrorIs(t, err, repositories.ErrReplayBatchNotFound)
}

func (s *replaySuite) limitsRunning(t *testing.T) {
	graph := s.graph(t, "test", 1)
	id := s.batch(t, "one", "two", "three")

	claimed := s.claim(t, id, 2)
	require.Len(t, claimed, 2)
	assert.Equal(t, "one", claimed[0].SourceWorkflowID)
	assert.NotEmpty(t, claimed[0].WorkflowID)
	assert.Empty(t, s.claim(t, id, 2), "claimed items count")

	s.replay(t, graph, claimed[0].WorkflowID, "one")
	require.NoError(t, s.Replays.EndItem(id, 1, repositories.ReplayItemStarted, ""))
	assert.Empty(t, s.claim(t, id, 2), "a replay that has not ended counts")

	require.NoError(t, s.Replays.EndItem(id, 2, repositories.ReplayItemSkipped, "it was deleted"))
	last := s.claim(t, id, 2)
	require.Len(t, last, 1, "a skipped execution does not count")
	require.NoError(t, s.Replays.EndItem(id, 3, repositories.ReplayItemSkipped, "it was deleted"))
	assert.Empty(t, s.claim(t, id, 2))
	batch, counts := s.find(t, id)
	assert.Equal(t, repositories.ReplayBatchRunning, batch.State, "a replay is still open")
	assert.ElementsMatch(t, []repositories.ReplayBatchCount{
		{State: repositories.ReplayItemStarted, WorkflowState: "untriggered", Items: 1},
		{State: repositories.ReplayItemSkipped, Items: 2},
	}, counts)

	ended := workflow.New(pkgwf.ID(claimed[0].WorkflowID), graph, "staging")
	ended.SetState(workflow.StateFinished)
	require.NoError(t, s.Workflows.Save(ended))
	assert.Empty(t, s.claim(t, id, 2))
	batch, _ = s.find(t, id)
	assert.Equal(t, repositories.ReplayBatchFinished, batch.State)
	assert.NotNil(t, batch.EndedAt)
	items, err := s.Replays.FindBatchItems(id, 0, 10)
	require.NoError(t, err)
	require.Len(t, items, 3)
	assert.Equal(t, "finished", items[0].WorkflowState)
	assert.Equal(t, "it was deleted", items[1].Reason)
}

func (s *replaySuite) concurrentClaims(t *testing.T) {
	const total, maxRunning, nodes = 12, 5, 4
	sources := make([]string, total)
	for i := range sources {
		sources[i] = uuid.NewString()
	}
	id := s.batch(t, sources...)

	seen := map[int]int{}
	for range total {
		var mu sync.Mutex
		var wg sync.WaitGroup
		var round []repositories.ReplayItem
		for range nodes {
			wg.Go(func() {
				items, err := s.Replays.ClaimItems(id, maxRunning)
				assert.NoError(t, err)
				mu.Lock()
				defer mu.Unlock()
				round = append(round, items...)
			})
		}
		wg.Wait()
		assert.LessOrEqual(t, len(round), maxRunning)
		for _, item := range round {
			seen[item.Position]++
			require.NoError(t, s.Replays.EndItem(id, item.Position, repositories.ReplayItemSkipped, "test"))
		}
	}
	assert.Len(t, seen, total)
	for position, times := range seen {
		assert.Equal(t, 1, times, "item %d", position)
	}
}

func (s *replaySuite) takesOverClaim(t *testing.T) {
	id := s.batch(t, "one")
	first := s.claim(t, id, 1)
	require.Len(t, first, 1)
	assert.Empty(t, s.claim(t, id, 1))

	s.AgeBatch(t, id, 2*repositories.ReplayClaimTimeout)
	assert.Equal(t, first, s.claim(t, id, 1), "the same workflow ID, so it cannot start twice")
}

func (s *replaySuite) cancels(t *testing.T) {
	id := s.batch(t, "one", "two")
	require.Len(t, s.claim(t, id, 1), 1)

	cancelled, err := s.Replays.CancelBatch(id)
	require.NoError(t, err)
	assert.True(t, cancelled)
	assert.Empty(t, s.claim(t, id, 5))
	require.NoError(t, s.Replays.EndItem(id, 1, repositories.ReplayItemStarted, ""))
	batch, counts := s.find(t, id)
	assert.Equal(t, repositories.ReplayBatchCancelled, batch.State)
	assert.ElementsMatch(t, []repositories.ReplayBatchCount{
		{State: repositories.ReplayItemStarted, Items: 1}, {State: repositories.ReplayItemCancelled, Items: 1},
	}, counts)

	cancelled, err = s.Replays.CancelBatch(id)
	require.NoError(t, err)
	assert.False(t, cancelled)
	running, err := s.Replays.FindRunningBatches()
	require.NoError(t, err)
	assert.Empty(t, running)
}

func (s *replaySuite) deletesOldBatches(t *testing.T) {
	old, recent, open := s.batch(t, "one"), s.batch(t, "one"), s.batch(t, "one")
	for _, id := range []string{old, recent} {
		_, err := s.Replays.CancelBatch(id)
		require.NoError(t, err)
	}
	s.AgeBatch(t, old, expiredAge)
	s.AgeBatch(t, recent, recentAge)
	s.AgeBatch(t, open, expiredAge)

	deleted, err := s.Retention.DeleteReplayBatches(testRetention)
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	_, _, err = s.Replays.FindBatch(old)
	require.ErrorIs(t, err, repositories.ErrReplayBatchNotFound)
	s.find(t, recent)
	s.find(t, open)
	assert.Equal(t, 2, s.CountRows(t, "replay_batch_items"))
	assert.Equal(t, 4, s.CountRows(t, "replay_batch_kept_steps"))
	exists, err := s.objects.Exists(t.Context(), repositories.ReplayBatchPrefix(old)+"input.json")
	require.NoError(t, err)
	assert.False(t, exists)
}

func (s *replaySuite) deletesReplay(t *testing.T) {
	graph := s.graph(t, "test", 1)
	id := uuid.NewString()
	s.replay(t, graph, id, "deleted-before")
	ended := workflow.New(pkgwf.ID(id), graph, "staging")
	ended.SetState(workflow.StateFinished)
	require.NoError(t, s.Workflows.Save(ended))
	time.Sleep(5 * time.Millisecond)

	deleted, err := s.Retention.Delete(id, time.Millisecond)
	require.NoError(t, err)
	assert.True(t, deleted)
	assert.Zero(t, s.CountRows(t, "execution_replays"))
}
