package postgres_test

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// TestUndo_IsStored runs against a real PostgreSQL. Set FUSE_TEST_POSTGRES_DSN to enable it.
func TestUndo_IsStored(t *testing.T) {
	dsn := os.Getenv("FUSE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("FUSE_TEST_POSTGRES_DSN not set; skipping PostgreSQL integration test")
	}
	require.NoError(t, postgres.RunMigrations(dsn))
	pool, err := pgxpool.New(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	store := objectstore.NewMemoryObjectStore()
	graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	require.NoError(t, postgres.NewGraphRepository(pool, store).Save(graph))
	id := uuid.NewString()
	wf := workflow.New(pkgwf.ID(id), graph, "default")
	wf.SetState(workflow.StateRunning)
	require.NoError(t, postgres.NewWorkflowRepository(pool, store).Save(wf))

	t.Run("journal", func(t *testing.T) {
		repotest.Accept(t, postgres.NewWorkflowRepository(pool, store), postgres.NewJournalRepository(pool, store), graph)
	})
	t.Run("trace", func(t *testing.T) {
		repotest.TraceUndos(t, postgres.NewTraceRepository(pool, store), id)
	})

	t.Run("journal", func(t *testing.T) {
		journal := postgres.NewJournalRepository(pool, store)
		types := []workflow.JournalEntryType{
			workflow.JournalUndoBegun, workflow.JournalUndoStarted, workflow.JournalUndoAccepted, workflow.JournalUndoRetrying,
			workflow.JournalUndoCompleted, workflow.JournalUndoFailed, workflow.JournalUndoSkipped,
		}
		for i, entryType := range types {
			require.NoError(t, journal.Append(id, workflow.JournalEntry{Sequence: uint64(i) + 1, Timestamp: time.Now(), Type: entryType}))
		}
		entries, err := journal.LoadAll(id)
		require.NoError(t, err)
		require.Len(t, entries, len(types))
		for i, entryType := range types {
			assert.Equal(t, entryType, entries[i].Type)
		}
	})
}
