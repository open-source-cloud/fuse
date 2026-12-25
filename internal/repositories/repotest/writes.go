package repotest

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// RowLimit is the payload limit that the repositories of WriteStores must have.
const RowLimit = 100

// WriteStores are the repositories that a run writes to while it goes on, over one database.
type WriteStores struct {
	Workflows repositories.WorkflowRepository
	Journal   repositories.JournalRepository
	Traces    repositories.TraceRepository
	Claims    repositories.ClaimRepository
	Objects   objectstore.ObjectStore
}

// Writes checks what a run stores (ADR-0102, ADR-0103). The graph is stored.
func Writes(t *testing.T, stores WriteStores, graph *workflow.Graph) {
	create := func(t *testing.T) *workflow.Workflow {
		t.Helper()
		wf := workflow.New(pkgwf.NewID(), graph, "default")
		wf.Accept(map[string]any{"n": 1})
		require.NoError(t, stores.Workflows.CreateClaimed(wf, "node"))
		return wf
	}
	entry := func(sequence uint64, node string) workflow.JournalEntry {
		return workflow.JournalEntry{Sequence: sequence, Timestamp: time.Now(), Type: workflow.JournalStepStarted, FunctionNodeID: node, ExecID: "exec-" + node}
	}

	t.Run("small payloads stay in the row and large ones go to the object store", func(t *testing.T) {
		wf := create(t)
		id := wf.ID().String()
		small, large := entry(2, "small"), entry(3, "large")
		small.Input = map[string]any{"text": "short"}
		large.Input = map[string]any{"text": strings.Repeat("x", RowLimit)}
		wf.RestoreAggregatedOutput(map[string]any{"small": "output"})

		require.NoError(t, stores.Journal.Append(id, small, large))
		require.NoError(t, stores.Workflows.Save(wf))

		found, err := stores.Journal.LoadAll(id)
		require.NoError(t, err)
		require.Len(t, found, 3)
		assert.Equal(t, small.Input, found[1].Input)
		assert.Equal(t, large.Input, found[2].Input)
		reloaded, err := stores.Workflows.Get(id)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"small": "output"}, reloaded.AggregatedOutputSnapshot())
		_, err = stores.Objects.Get(t.Context(), "workflows/"+id+"/journal/3/input.json")
		require.NoError(t, err)
		for _, key := range []string{"journal/2/input.json", "output.json"} {
			_, err = stores.Objects.Get(t.Context(), "workflows/"+id+"/"+key)
			require.ErrorIs(t, err, objectstore.ErrObjectNotFound)
		}
	})

	t.Run("a long journal with parent threads", func(t *testing.T) {
		id := create(t).ID().String()
		entries := make([]workflow.JournalEntry, 450)
		for i := range entries {
			entries[i] = entry(uint64(i+2), fmt.Sprint(i))
			entries[i].ParentThreads = []uint16{1, uint16(i)} //nolint:gosec // below 450
		}

		require.NoError(t, stores.Journal.Append(id, entries...))

		found, err := stores.Journal.LoadAll(id)
		require.NoError(t, err)
		require.Len(t, found, len(entries)+1)
		assert.Equal(t, []uint16{1, 449}, found[450].ParentThreads)
	})

	t.Run("a repeated append adds only what is not stored", func(t *testing.T) {
		id := create(t).ID().String()
		first, second := entry(2, "a"), entry(3, "b")
		require.NoError(t, stores.Journal.Append(id, first))

		require.NoError(t, stores.Journal.Append(id, first, second))
		require.NoError(t, stores.Journal.Append(id, first, second))

		found, err := stores.Journal.LoadAll(id)
		require.NoError(t, err)
		assert.Len(t, found, 3)
		err = stores.Journal.Append(id, entry(3, "other"))
		require.ErrorIs(t, err, repositories.ErrJournalConflict, "another entry is not taken for the stored one")
		assert.False(t, repositories.Unavailable(err), "it is of no use to try again")
	})

	t.Run("a node finds its open workflows", func(t *testing.T) {
		node := pkgwf.NewID().String()
		var open []string
		for _, state := range []workflow.State{workflow.StateUntriggered, workflow.StateRunning, workflow.StateSleeping, workflow.StateFinished, workflow.StateError} {
			wf := workflow.New(pkgwf.NewID(), graph, "default")
			wf.Accept(nil)
			require.NoError(t, stores.Workflows.CreateClaimed(wf, node))
			wf.SetState(state)
			require.NoError(t, stores.Workflows.Save(wf))
			if state == workflow.StateRunning || state == workflow.StateSleeping {
				open = append(open, wf.ID().String())
			}
		}
		create(t) // another node has it

		found, err := stores.Claims.OpenWorkflows(node)

		require.NoError(t, err)
		assert.ElementsMatch(t, open, found)
	})

	t.Run("runs that write at the same time do not mix or fail each other", func(t *testing.T) {
		taken := create(t)
		var wg sync.WaitGroup
		runs := make([]*workflow.Workflow, 60)
		for i := range runs {
			wg.Go(func() {
				wf := workflow.New(pkgwf.NewID(), graph, "default")
				wf.Accept(map[string]any{"run": i})
				runs[i] = wf
				id := wf.ID().String()
				assert.NoError(t, stores.Workflows.CreateClaimed(wf, "node"))
				assert.NoError(t, stores.Journal.Append(id, entry(2, "a"), entry(3, "b")))
				assert.Error(t, stores.Journal.Append(id, entry(3, "wrong")))
				again := workflow.New(taken.ID(), graph, "default")
				again.Accept(nil)
				assert.ErrorIs(t, stores.Workflows.CreateClaimed(again, "other"), repositories.ErrWorkflowExists)
				wf.SetState(workflow.StateFinished)
				assert.NoError(t, stores.Traces.Save(&workflow.ExecutionTrace{WorkflowID: id, SchemaID: graph.ID(), Status: workflow.StateFinished, TriggeredAt: time.Now()}))
				assert.NoError(t, stores.Workflows.Save(wf))
			})
		}
		wg.Wait()

		for i, wf := range runs {
			entries, err := stores.Journal.LoadAll(wf.ID().String())
			require.NoError(t, err)
			require.Len(t, entries, 3)
			assert.Equal(t, map[string]any{"run": float64(i)}, entries[0].Input)
			stored, err := stores.Workflows.Get(wf.ID().String())
			require.NoError(t, err)
			assert.Equal(t, workflow.StateFinished, stored.State())
		}
	})
}
