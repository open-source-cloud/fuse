package repotest

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// RetentionStores holds the repositories of one database, all on the same object store.
type RetentionStores struct {
	Retention  repositories.RetentionRepository
	Orphans    repositories.OrphanRepository
	Graphs     repositories.GraphRepository
	Workflows  repositories.WorkflowRepository
	Journal    repositories.JournalRepository
	Traces     repositories.TraceRepository
	Awakeables repositories.AwakeableRepository
	Approvals  repositories.ApprovalRepository
	Signals    repositories.SignalRepository
	Claims     repositories.ClaimRepository
	Schedules  repositories.ScheduleRepository
	Slots      repositories.SlotRepository
	Debounces  repositories.DebounceRepository
	// SetAge makes a workflow look last touched that long ago.
	SetAge func(t *testing.T, workflowID string, age time.Duration)
	// CountRows counts the rows of a table.
	CountRows func(t *testing.T, table string) int
}

// executionTables are the tables that hold rows of one execution on both databases.
var executionTables = []string{
	"workflows", "sub_workflow_refs", "journal_entries", "execution_traces",
	"awakeables", "approvals", "approval_recipients", "workflow_signals",
	"concurrency_slots", "schedule_runs", "debounce_windows", "debounce_events",
}

// brokenStore fails to delete, like a bucket that cannot be reached.
type brokenStore struct {
	objectstore.ObjectStore
	broken atomic.Bool
	full   atomic.Bool
}

func (s *brokenStore) Put(ctx context.Context, key string, data []byte) error {
	if s.full.Load() {
		return errors.New("bucket not reachable")
	}
	return s.ObjectStore.Put(ctx, key, data)
}

func (s *brokenStore) DeletePrefix(ctx context.Context, prefix string) error {
	if s.broken.Load() {
		return errors.New("bucket not reachable")
	}
	return s.ObjectStore.DeletePrefix(ctx, prefix)
}

const (
	testRetention = 24 * time.Hour
	expiredAge    = 25 * time.Hour
	recentAge     = 23 * time.Hour
)

type retentionSuite struct {
	RetentionStores
	objects *brokenStore
}

// Retention checks a RetentionRepository. open empties the database and returns its repositories.
func Retention(t *testing.T, open func(t *testing.T, store objectstore.ObjectStore) RetentionStores) {
	t.Helper()
	for name, test := range map[string]func(*retentionSuite, *testing.T){
		"only old ended executions expire":         (*retentionSuite).onlyOldEnded,
		"everything of the execution goes":         (*retentionSuite).deletesEverything,
		"a sub-workflow stays with its parent":     (*retentionSuite).subWorkflowStays,
		"a parent stays while a child is open":     (*retentionSuite).parentStays,
		"a failed payload delete keeps the rows":   (*retentionSuite).failedPayloadDelete,
		"replicas do not delete the same one":      (*retentionSuite).concurrentReplicas,
		"find pages by row":                        (*retentionSuite).pages,
		"a node that stops does not reset the age": (*retentionSuite).releaseKeepsAge,
		"payloads with a row are known":            (*retentionSuite).knownPayloads,
		"an archived journal can still be read":    (*retentionSuite).archivedJournal,
		"only old ended executions are archived":   (*retentionSuite).archivesOnlyOldEnded,
		"a retry goes on after its archive":        (*retentionSuite).retryAfterArchive,
		"a failed archive keeps the entries":       (*retentionSuite).failedArchive,
		"an archive is deleted with its execution": (*retentionSuite).deletesArchive,
		"a reader finds a journal being archived":  (*retentionSuite).readsWhileArchiving,
		"replicas do not archive the same one":     (*retentionSuite).concurrentArchives,
	} {
		t.Run(name, func(t *testing.T) {
			objects := &brokenStore{ObjectStore: objectstore.NewMemoryObjectStore()}
			test(&retentionSuite{RetentionStores: open(t, objects), objects: objects}, t)
		})
	}
}

func (s *retentionSuite) execution(t *testing.T, state workflow.State, age time.Duration) string {
	t.Helper()
	graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	require.NoError(t, s.Graphs.Save(graph))
	wf := workflow.New(pkgwf.NewID(), graph, "default")
	wf.SetState(state)
	wf.RestoreAggregatedOutput(map[string]any{"answer": 42})
	require.NoError(t, s.Workflows.Save(wf))
	s.SetAge(t, wf.ID().String(), age)
	return wf.ID().String()
}

func (s *retentionSuite) subWorkflow(t *testing.T, parent, child string) {
	t.Helper()
	require.NoError(t, s.Workflows.SaveSubWorkflowRef(&workflow.SubWorkflowRef{
		ParentWorkflowID: pkgwf.ID(parent), ParentExecID: pkgwf.NewExecID(0),
		ChildWorkflowID: pkgwf.ID(child), ChildSchemaID: "child",
	}))
}

func (s *retentionSuite) expired(t *testing.T) []string {
	t.Helper()
	found, err := s.Retention.FindExpired(testRetention, 0, 100)
	require.NoError(t, err)
	ids := make([]string, 0, len(found))
	for _, e := range found {
		ids = append(ids, e.WorkflowID)
	}
	return ids
}

func (s *retentionSuite) delete(t *testing.T, id string) bool {
	t.Helper()
	deleted, err := s.Retention.Delete(id, testRetention)
	require.NoError(t, err)
	return deleted
}

func (s *retentionSuite) onlyOldEnded(t *testing.T) {
	ended := []workflow.State{workflow.StateFinished, workflow.StateError, workflow.StateCancelled}
	old := make([]string, 0, len(ended))
	open := []workflow.State{workflow.StateUntriggered, workflow.StateRunning, workflow.StateSleeping}
	kept := make([]string, 0, len(ended)+len(open))
	for _, state := range ended {
		old = append(old, s.execution(t, state, expiredAge))
		kept = append(kept, s.execution(t, state, recentAge))
	}
	for _, state := range open {
		kept = append(kept, s.execution(t, state, 100*expiredAge))
	}

	assert.Equal(t, old, s.expired(t))
	for _, id := range kept {
		assert.False(t, s.delete(t, id))
		assert.True(t, s.Workflows.Exists(id))
	}
	for _, id := range old {
		assert.True(t, s.delete(t, id))
		assert.False(t, s.Workflows.Exists(id))
		assert.False(t, s.delete(t, id), "it is gone")
	}
}

// fill stores one of everything an execution can have, and returns the keys of its payloads.
func (s *retentionSuite) fill(t *testing.T, id string) []string {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	execID := pkgwf.NewExecID(0)
	payload := map[string]any{"n": 1}

	require.NoError(t, s.Journal.Append(id, workflow.JournalEntry{
		Sequence: 1, Timestamp: now, Type: workflow.JournalStepStarted, ThreadID: 1,
		ParentThreads: []uint16{0}, ExecID: execID.String(), Input: payload,
	}))
	require.NoError(t, s.Traces.Save(&workflow.ExecutionTrace{
		WorkflowID: id, SchemaID: "schema", Status: workflow.StateFinished, TriggeredAt: now,
		Steps: []workflow.ExecutionStepTrace{{
			ExecID: execID.String(), FunctionNodeID: "node", StartedAt: now, Input: payload, Status: "completed", Attempt: 1,
			Undo: &workflow.StepUndoTrace{ExecID: pkgwf.NewExecID(1).String(), Function: "x/undo", Status: workflow.UndoDone, StartedAt: now, Input: payload, Attempt: 1},
		}},
	}))
	awakeableID := pkgwf.NewID().String()
	require.NoError(t, s.Awakeables.Save(&workflow.Awakeable{
		ID: awakeableID, WorkflowID: pkgwf.ID(id), ExecID: execID, CreatedAt: now, Status: workflow.AwakeablePending,
		Result: payload,
	}))
	require.NoError(t, s.Awakeables.Resolve(awakeableID, payload, ""))
	created, err := s.Approvals.Create(&approval.Approval{
		ID: pkgwf.NewID().String(), WorkflowID: pkgwf.ID(id), ExecID: execID, Title: "Pay", Message: "Pay it",
		Language: approval.LanguagePortuguese, Status: approval.StatusPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Recipients: []approval.Recipient{{Channel: approval.ChannelEmail, Address: "ana@example.com"}},
	})
	require.NoError(t, err)
	require.True(t, created)
	sig, err := signals.NewAwakeableResolved(pkgwf.ID(id), awakeableID, execID, 0, payload)
	require.NoError(t, err)
	_, err = s.Signals.Enqueue(sig)
	require.NoError(t, err)
	s.scheduleRun(t, id)
	require.NoError(t, s.Slots.Take(repositories.SlotRequest{WorkflowID: id, SchemaID: "schema", Limit: 1}))
	_, _, err = s.Debounces.Join("node", repositories.DebounceRequest{WorkflowID: id, SchemaID: "schema", Key: id, Wait: time.Hour, MaxWait: time.Hour})
	require.NoError(t, err)
	snapshot := "workflows/" + id + "/execution-snapshot.json"
	step := "workflows/" + id + "/trace/" + execID.String() + "/input.json"
	for _, key := range []string{snapshot, step} { // written before ADR-0102
		require.NoError(t, s.objects.Put(context.Background(), key, []byte("{}")))
	}

	rows := "files/tmp/" + id + "/" + execID.String() + ".jsonl.gz"
	require.NoError(t, s.objects.Put(context.Background(), rows, []byte("{}")))

	return []string{
		snapshot,
		rows,
		"workflows/" + id + "/output.json",
		"workflows/" + id + "/journal/1/input.json",
		step,
		"awakeables/" + awakeableID + "/result.json",
	}
}

// scheduleRun stores a run of a schedule that started the workflow.
func (s *retentionSuite) scheduleRun(t *testing.T, id string) {
	t.Helper()
	schemaID := mocks.SmallTestGraphSchema().ID
	from := time.Now().UTC().Truncate(time.Second)
	_, err := s.Schedules.Create(&schedule.State{SchemaID: schemaID, Expression: "@daily", Cursor: from})
	require.NoError(t, err)
	state, err := s.Schedules.Get(schemaID)
	require.NoError(t, err)
	run := schedule.NewRun(schemaID, state.Cursor.Add(time.Second), "", schedule.RunEnded)
	run.WorkflowID = id
	moved, err := s.Schedules.Advance(schemaID, state.Cursor, run.ScheduledFor, []*schedule.Run{run}, nil)
	require.NoError(t, err)
	require.True(t, moved)
}

func (s *retentionSuite) assertObjects(t *testing.T, keys []string, want bool) {
	t.Helper()
	for _, key := range keys {
		exists, err := s.objects.Exists(context.Background(), key)
		require.NoError(t, err)
		assert.Equal(t, want, exists, key)
	}
}

func (s *retentionSuite) deletesEverything(t *testing.T) {
	kept := s.execution(t, workflow.StateFinished, recentAge)
	keptKeys := s.fill(t, kept)
	keptChild := s.execution(t, workflow.StateFinished, recentAge)
	s.subWorkflow(t, kept, keptChild)
	before := map[string]int{}
	for _, table := range executionTables {
		before[table] = s.CountRows(t, table)
		require.NotZero(t, before[table], table)
	}
	graphs := s.CountRows(t, "graph_schemas")

	gone := s.execution(t, workflow.StateFinished, expiredAge)
	goneKeys := s.fill(t, gone)
	child := s.execution(t, workflow.StateFinished, expiredAge)
	s.subWorkflow(t, gone, child)
	s.SetAge(t, gone, expiredAge)
	s.assertObjects(t, append(goneKeys, keptKeys...), true)

	require.True(t, s.delete(t, gone))
	require.True(t, s.delete(t, child))

	for _, table := range executionTables {
		assert.Equal(t, before[table], s.CountRows(t, table), table)
	}
	assert.Equal(t, graphs, s.CountRows(t, "graph_schemas"), "definitions stay")
	s.assertObjects(t, goneKeys, false)
	s.assertObjects(t, keptKeys, true)
}

func (s *retentionSuite) subWorkflowStays(t *testing.T) {
	for _, parentState := range []workflow.State{workflow.StateRunning, workflow.StateError} {
		parent := s.execution(t, parentState, recentAge)
		child := s.execution(t, workflow.StateFinished, expiredAge)
		s.subWorkflow(t, parent, child)

		assert.Empty(t, s.expired(t), "the parent may still read the output of the child")
		assert.False(t, s.delete(t, child))
	}
}

func (s *retentionSuite) parentStays(t *testing.T) {
	parent := s.execution(t, workflow.StateFinished, expiredAge)
	child := s.execution(t, workflow.StateSleeping, expiredAge)
	s.subWorkflow(t, parent, child)

	assert.Empty(t, s.expired(t))
	assert.False(t, s.delete(t, parent))
}

func (s *retentionSuite) failedPayloadDelete(t *testing.T) {
	id := s.execution(t, workflow.StateFinished, expiredAge)
	keys := s.fill(t, id)
	s.SetAge(t, id, expiredAge)

	s.objects.broken.Store(true)
	deleted, err := s.Retention.Delete(id, testRetention)
	require.Error(t, err)
	assert.False(t, deleted)
	assert.Equal(t, []string{id}, s.expired(t), "the next cleanup finds it again")
	assert.Equal(t, 1, s.CountRows(t, "journal_entries"))

	s.objects.broken.Store(false)
	assert.True(t, s.delete(t, id))
	s.assertObjects(t, keys, false)
}

func (s *retentionSuite) concurrentReplicas(t *testing.T) {
	const executions, replicas = 20, 3
	for range executions {
		s.execution(t, workflow.StateFinished, expiredAge)
	}
	ids := s.expired(t)
	require.Len(t, ids, executions)

	var deletes atomic.Int32
	var wg sync.WaitGroup
	for range replicas {
		wg.Go(func() {
			for _, id := range ids {
				deleted, err := s.Retention.Delete(id, testRetention)
				assert.NoError(t, err)
				if deleted {
					deletes.Add(1)
				}
			}
		})
	}
	wg.Wait()

	assert.EqualValues(t, executions, deletes.Load())
	assert.Zero(t, s.CountRows(t, "workflows"))
}

func (s *retentionSuite) pages(t *testing.T) {
	first := s.execution(t, workflow.StateFinished, expiredAge)
	second := s.execution(t, workflow.StateFinished, expiredAge)

	page, err := s.Retention.FindExpired(testRetention, 0, 1)
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, first, page[0].WorkflowID)

	page, err = s.Retention.FindExpired(testRetention, page[0].RowID, 1)
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, second, page[0].WorkflowID)
}

func (s *retentionSuite) releaseKeepsAge(t *testing.T) {
	id := s.execution(t, workflow.StateFinished, recentAge)
	claimed, err := s.Claims.ClaimWorkflow("node-a", id)
	require.NoError(t, err)
	require.True(t, claimed)
	s.SetAge(t, id, expiredAge)

	require.NoError(t, s.Claims.ReleaseWorkflows("node-a"))

	assert.Equal(t, []string{id}, s.expired(t))
}

func (s *retentionSuite) knownPayloads(t *testing.T) {
	id := s.execution(t, workflow.StateFinished, recentAge)
	awakeableID, unknown := pkgwf.NewID().String(), pkgwf.NewID().String()
	require.NoError(t, s.Awakeables.Save(&workflow.Awakeable{
		ID: awakeableID, WorkflowID: pkgwf.ID(id), ExecID: pkgwf.NewExecID(0),
		CreatedAt: time.Now().UTC(), Status: workflow.AwakeablePending,
	}))
	ids := []string{unknown, id, awakeableID}

	workflows, err := s.Orphans.KnownWorkflows(ids)
	require.NoError(t, err)
	assert.Equal(t, []string{id}, workflows)
	awakeables, err := s.Orphans.KnownAwakeables(ids)
	require.NoError(t, err)
	assert.Equal(t, []string{awakeableID}, awakeables)
	none, err := s.Orphans.KnownWorkflows(nil)
	require.NoError(t, err)
	assert.Empty(t, none)
}
