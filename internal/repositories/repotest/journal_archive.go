package repotest

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// journal stores entries of every shape from a sequence on: a small payload, a large one that has its own
// object, a failure, and one with no payload.
func (s *retentionSuite) journal(t *testing.T, id string, first uint64) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	execID := pkgwf.NewExecID(0).String()
	result := pkgwf.NewFunctionResultSuccessWith(map[string]any{"name": "Zoë <b>", "n": 1.5})
	require.NoError(t, s.Journal.Append(id,
		workflow.JournalEntry{
			Sequence: first, Timestamp: now, Type: workflow.JournalStepStarted, ThreadID: 4000, FunctionNodeID: "node",
			ParentThreads: []uint16{0, 3}, ExecID: execID, Input: map[string]any{"text": strings.Repeat("large ", 5000)},
		},
		workflow.JournalEntry{Sequence: first + 1, Timestamp: now, Type: workflow.JournalStepFailed, ExecID: execID, FunctionNodeID: "node", Result: &result},
		workflow.JournalEntry{Sequence: first + 2, Timestamp: now, Type: workflow.JournalStateChanged, State: workflow.StateError, Data: map[string]any{"k": "v"}},
		workflow.JournalEntry{Sequence: first + 3, Timestamp: now, Type: workflow.JournalThreadDone, ThreadID: 1},
	))
}

func (s *retentionSuite) archive(t *testing.T, id string) bool {
	t.Helper()
	archived, err := s.Retention.Archive(id, testRetention)
	require.NoError(t, err)
	return archived
}

func (s *retentionSuite) unarchived(t *testing.T) []string {
	t.Helper()
	found, err := s.Retention.FindUnarchived(testRetention, 0, 100)
	require.NoError(t, err)
	ids := make([]string, 0, len(found))
	for _, e := range found {
		ids = append(ids, e.WorkflowID)
	}
	return ids
}

// journalView is everything that the JournalRepository answers about an execution.
type journalView struct {
	All, Steps, Failed []workflow.JournalEntry
	Last               uint64
}

func (s *retentionSuite) view(t *testing.T, id string) (v journalView) {
	t.Helper()
	var err error
	v.All, err = s.Journal.LoadAll(id)
	require.NoError(t, err)
	v.Steps, err = s.Journal.LoadSteps(id)
	require.NoError(t, err)
	v.Failed, err = s.Journal.FindFailed(id)
	require.NoError(t, err)
	v.Last, err = s.Journal.LastSequence(id)
	require.NoError(t, err)
	for _, entries := range [][]workflow.JournalEntry{v.All, v.Steps, v.Failed} {
		for i := range entries {
			entries[i].Timestamp = entries[i].Timestamp.UTC()
		}
	}
	return v
}

func (s *retentionSuite) archivedJournal(t *testing.T) {
	id := s.execution(t, workflow.StateError, expiredAge)
	s.journal(t, id, 1)
	s.SetAge(t, id, expiredAge)
	before := s.view(t, id)
	require.Len(t, before.All, 4)
	require.Len(t, before.Failed, 1)

	require.True(t, s.archive(t, id))

	assert.Zero(t, s.CountRows(t, "journal_entries"))
	assert.Equal(t, before, s.view(t, id))
	assert.True(t, s.Workflows.Exists(id), "the execution stays")
	assert.Empty(t, s.unarchived(t))
	assert.False(t, s.archive(t, id), "there is nothing left to move")
}

func (s *retentionSuite) archivesOnlyOldEnded(t *testing.T) {
	old := s.execution(t, workflow.StateFinished, expiredAge)
	recent := s.execution(t, workflow.StateFinished, recentAge)
	open := s.execution(t, workflow.StateSleeping, expiredAge)
	s.execution(t, workflow.StateFinished, expiredAge) // it has no journal
	for id, age := range map[string]time.Duration{old: expiredAge, recent: recentAge, open: expiredAge} {
		s.journal(t, id, 1)
		s.SetAge(t, id, age)
	}

	assert.Equal(t, []string{old}, s.unarchived(t))
	assert.False(t, s.archive(t, recent))
	assert.False(t, s.archive(t, open))
	assert.True(t, s.archive(t, old))
	assert.Equal(t, 8, s.CountRows(t, "journal_entries"))
}

func (s *retentionSuite) retryAfterArchive(t *testing.T) {
	id := s.execution(t, workflow.StateError, expiredAge)
	s.journal(t, id, 1)
	s.SetAge(t, id, expiredAge)
	require.True(t, s.archive(t, id))

	s.journal(t, id, 5)
	before := s.view(t, id)
	require.Len(t, before.All, 8)
	assert.Len(t, before.Failed, 2)
	assert.EqualValues(t, 8, before.Last)
	for i, entry := range before.All {
		assert.EqualValues(t, i+1, entry.Sequence)
	}

	s.SetAge(t, id, expiredAge)
	require.True(t, s.archive(t, id))

	assert.Zero(t, s.CountRows(t, "journal_entries"))
	assert.Equal(t, before, s.view(t, id))
}

func (s *retentionSuite) failedArchive(t *testing.T) {
	id := s.execution(t, workflow.StateFinished, expiredAge)
	s.journal(t, id, 1)
	s.SetAge(t, id, expiredAge)
	before := s.view(t, id)

	s.objects.full.Store(true)
	archived, err := s.Retention.Archive(id, testRetention)
	require.Error(t, err)
	assert.False(t, archived)
	assert.Equal(t, before, s.view(t, id))
	assert.Equal(t, []string{id}, s.unarchived(t), "the next cleanup finds it again")

	s.objects.full.Store(false)
	assert.True(t, s.archive(t, id))
}

func (s *retentionSuite) deletesArchive(t *testing.T) {
	id := s.execution(t, workflow.StateFinished, expiredAge)
	keys := s.fill(t, id)
	s.SetAge(t, id, expiredAge)
	require.True(t, s.archive(t, id))
	keys = append(keys, repositories.JournalArchiveKey(id))
	s.assertObjects(t, keys, true)

	require.True(t, s.delete(t, id))

	assert.Zero(t, s.CountRows(t, "journal_archives"))
	s.assertObjects(t, keys, false)
}

func (s *retentionSuite) readsWhileArchiving(t *testing.T) {
	const executions = 15
	ids := make([]string, executions)
	for i := range ids {
		ids[i] = s.execution(t, workflow.StateFinished, expiredAge)
		s.journal(t, ids[i], 1)
		s.SetAge(t, ids[i], expiredAge)
	}
	ctx, stop := context.WithCancel(t.Context())
	var readers sync.WaitGroup
	for range 3 {
		readers.Go(func() {
			for ctx.Err() == nil {
				for _, id := range ids {
					entries, err := s.Journal.LoadAll(id)
					assert.NoError(t, err)
					assert.Len(t, entries, 4)
				}
			}
		})
	}
	for _, id := range ids {
		assert.True(t, s.archive(t, id))
	}
	stop()
	readers.Wait()
}

func (s *retentionSuite) concurrentArchives(t *testing.T) {
	id := s.execution(t, workflow.StateFinished, expiredAge)
	s.journal(t, id, 1)
	s.SetAge(t, id, expiredAge)

	var archives atomic.Int32
	var replicas sync.WaitGroup
	for range 4 {
		replicas.Go(func() {
			archived, err := s.Retention.Archive(id, testRetention)
			assert.NoError(t, err)
			if archived {
				archives.Add(1)
			}
		})
	}
	replicas.Wait()

	assert.EqualValues(t, 1, archives.Load())
	assert.Len(t, s.view(t, id).All, 4)
}
