package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestJournalRepository_AppendAndLoadWithParentThreads(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewJournalRepository(db, store)
	saveWorkflow(t, db, store, "wf-j")
	now := time.Now().UTC().Truncate(time.Microsecond)

	err := repo.Append("wf-j",
		workflow.JournalEntry{Sequence: 1, Timestamp: now, Type: workflow.JournalStepStarted, ThreadID: 0,
			FunctionNodeID: "node-a", ExecID: "exec-a", Input: map[string]any{"x": float64(1)}},
		workflow.JournalEntry{Sequence: 2, Timestamp: now, Type: workflow.JournalStepFailed, ThreadID: 3,
			FunctionNodeID: "node-b", ExecID: "exec-b", ParentThreads: []uint16{2, 1, 65535}},
	)
	require.NoError(t, err)

	entries, err := repo.LoadAll("wf-j")
	require.NoError(t, err)
	last, err := repo.LastSequence("wf-j")
	require.NoError(t, err)
	failed, err := repo.FindFailed("wf-j")
	require.NoError(t, err)
	none, err := repo.LastSequence("wf-unknown")
	require.NoError(t, err)

	require.Len(t, entries, 2)
	assert.Equal(t, map[string]any{"x": float64(1)}, entries[0].Input)
	assert.Nil(t, entries[0].ParentThreads)
	assert.Equal(t, []uint16{2, 1, 65535}, entries[1].ParentThreads)
	assert.Equal(t, now, entries[1].Timestamp)
	assert.Equal(t, uint64(2), last)
	assert.Equal(t, uint64(0), none)
	require.Len(t, failed, 1)
	assert.Equal(t, "node-b", failed[0].FunctionNodeID)
	assert.Equal(t, uint16(3), failed[0].ThreadID)
}

func TestJournalRepository_StoresEveryEntryType(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewJournalRepository(db, store)
	saveWorkflow(t, db, store, "wf-types")
	types := []workflow.JournalEntryType{
		workflow.JournalStepStarted,
		workflow.JournalStepCompleted,
		workflow.JournalStepFailed,
		workflow.JournalStepRetrying,
		workflow.JournalThreadCreated,
		workflow.JournalThreadDone,
		workflow.JournalStateChanged,
		workflow.JournalSleepStarted,
		workflow.JournalSleepCompleted,
		workflow.JournalAwakeableCreated,
		workflow.JournalAwakeableResolved,
		workflow.JournalSubWorkflowStarted,
		workflow.JournalSubWorkflowCompleted,
		workflow.JournalStepManualRetry,
		workflow.JournalForEachStarted,
		workflow.JournalForEachIterationStarted,
		workflow.JournalForEachIterationCompleted,
		workflow.JournalForEachCompleted,
		workflow.JournalUndoBegun,
		workflow.JournalUndoStarted,
		workflow.JournalUndoAccepted,
		workflow.JournalUndoRetrying,
		workflow.JournalUndoCompleted,
		workflow.JournalUndoFailed,
		workflow.JournalUndoSkipped,
	}

	var sequence uint64
	for _, entryType := range types {
		sequence++
		require.NoError(t, repo.Append("wf-types", workflow.JournalEntry{
			Sequence: sequence, Timestamp: time.Now(), Type: entryType,
		}), "type %s", entryType)
	}

	entries, err := repo.LoadAll("wf-types")
	require.NoError(t, err)
	require.Len(t, entries, len(types))
	for i, entryType := range types {
		assert.Equal(t, entryType, entries[i].Type)
	}
}
