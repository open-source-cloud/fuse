package repotest

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runend"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// RunEnds checks a RunEndRepository. newWorkflow stores a workflow and returns its id.
func RunEnds(t *testing.T, repo repositories.RunEndRepository, newWorkflow func(t *testing.T) workflow.ID) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	end := func(id workflow.ID, sequence uint64, state string) *runend.End {
		return &runend.End{
			WorkflowID: id, Sequence: sequence, State: state, EndedAt: now,
			Notices: []runend.Notice{
				{Source: runend.SourceWorkflow, Position: 0, Status: runend.StatusPending, NextAttemptAt: now},
				{Source: runend.SourceEngine, Position: 0, Status: runend.StatusPending, NextAttemptAt: now.Add(time.Minute)},
			},
		}
	}
	create := func(t *testing.T, e *runend.End) *runend.End {
		t.Helper()
		created, err := repo.Create(e)
		require.NoError(t, err)
		require.True(t, created)
		return e
	}
	find := func(t *testing.T, id workflow.ID) []*runend.End {
		t.Helper()
		ends, err := repo.FindByWorkflow(id.String())
		require.NoError(t, err)
		for _, e := range ends {
			e.EndedAt = e.EndedAt.UTC()
			for i := range e.Notices {
				e.Notices[i].NextAttemptAt = e.Notices[i].NextAttemptAt.UTC()
			}
		}
		return ends
	}

	t.Run("stores each ending of a run once", func(t *testing.T) {
		id := newWorkflow(t)
		first := end(id, 7, "error")
		first.NodeID, first.Error = "pay", "sem conexão\nline 2"
		create(t, first)
		second := create(t, end(id, 12, "finished"))

		again := end(id, 7, "cancelled")
		created, err := repo.Create(again)
		require.NoError(t, err)

		assert.False(t, created)
		assert.Equal(t, []*runend.End{first, second}, find(t, id))
	})

	t.Run("a run nobody follows has none", func(t *testing.T) {
		assert.Empty(t, find(t, newWorkflow(t)))
	})

	t.Run("a due notice is claimed by one caller", func(t *testing.T) {
		e := create(t, end(newWorkflow(t), 3, "finished"))
		due, later := e.Key(e.Notices[0]), e.Key(e.Notices[1])
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				ok, err := repo.Claim(due, now, now.Add(time.Hour))
				assert.NoError(t, err)
				if ok {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		assert.EqualValues(t, 1, wins.Load())

		early, err := repo.Claim(later, now, now.Add(time.Hour))
		require.NoError(t, err)
		assert.False(t, early, "a notice that is not due yet")

		again, err := repo.Claim(due, now.Add(time.Hour), now.Add(2*time.Hour))
		require.NoError(t, err)
		assert.True(t, again, "the node that had it did not finish in time")
		assert.Equal(t, 2, find(t, e.WorkflowID)[0].Notices[0].Attempts)
	})

	t.Run("a finished notice is no longer pending", func(t *testing.T) {
		e := create(t, end(newWorkflow(t), 3, "finished"))
		sent, retry := e.Notices[0], e.Notices[1]
		sent.Status, sent.SentAt = runend.StatusSent, &now
		require.NoError(t, repo.Update(e.Key(sent), sent))
		retry.Error, retry.NextAttemptAt = "refused", now.Add(-time.Hour)
		require.NoError(t, repo.Update(e.Key(retry), retry))

		got := find(t, e.WorkflowID)[0]
		assert.Equal(t, runend.StatusSent, got.Notices[0].Status)
		require.NotNil(t, got.Notices[0].SentAt)
		assert.True(t, now.Equal(*got.Notices[0].SentAt))
		assert.Equal(t, "refused", got.Notices[1].Error)

		ok, err := repo.Claim(e.Key(sent), now.Add(time.Hour), now.Add(2*time.Hour))
		require.NoError(t, err)
		assert.False(t, ok)

		first, err := repo.FindPending(1)
		require.NoError(t, err)
		require.Len(t, first, 1)
		assert.Equal(t, e.Key(retry), first[0].Key, "the most urgent one comes first")
		pending, err := repo.FindPending(1000)
		require.NoError(t, err)
		for _, p := range pending {
			assert.NotEqual(t, e.Key(sent), p.Key)
		}
	})
}
