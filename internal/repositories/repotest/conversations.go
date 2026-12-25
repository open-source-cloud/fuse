package repotest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Conversations checks the turns of conversations. newWorkflow stores a workflow and returns its id.
func Conversations(t *testing.T, repo repositories.AgentRepository, newWorkflow func(t *testing.T) workflow.ID) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	newKey := func() agents.SessionKey { return agents.ConversationKey("prod", "schema", workflow.NewID().String()) }
	start := func(t *testing.T, key agents.SessionKey, message string) agents.Turn {
		t.Helper()
		turn := agents.Turn{
			Conversation: key, Run: agents.RunKey{WorkflowID: newWorkflow(t), ExecID: workflow.NewExecID(1)},
			Message: message, StartedAt: now,
		}
		require.NoError(t, repo.StartTurn(ctx, turn))
		return turn
	}
	events := func(ids ...string) []agents.Event {
		list := make([]agents.Event, 0, len(ids))
		for i, id := range ids {
			list = append(list, agents.Event{Sequence: int64(i + 1), ID: id, Author: "a", OccurredAt: now, Payload: []byte(id)})
		}
		return list
	}
	stored := func(t *testing.T, key agents.SessionKey, filter agents.EventFilter) (ids []string, sequences []int64) {
		t.Helper()
		found, err := repo.Events(ctx, key, filter)
		require.NoError(t, err)
		for _, e := range found {
			ids, sequences = append(ids, e.ID), append(sequences, e.Sequence)
		}
		return ids, sequences
	}

	t.Run("turns join the conversation in the order they end", func(t *testing.T) {
		key := newKey()
		first, second := start(t, key, "first"), start(t, key, "second")
		open, err := repo.Turns(ctx, key, agents.TurnFilter{OpenOnly: true})
		require.NoError(t, err)
		assert.Equal(t, []agents.Turn{first, second}, open)

		require.NoError(t, repo.EndTurn(ctx, second.Run, now.Add(time.Second), events("c", "d")))
		require.NoError(t, repo.EndTurn(ctx, first.Run, now.Add(2*time.Second), events("a", "b")))

		ids, sequences := stored(t, key, agents.EventFilter{})
		assert.Equal(t, []string{"c", "d", "a", "b"}, ids)
		assert.Equal(t, []int64{1, 2, 3, 4}, sequences)
		ids, _ = stored(t, key, agents.EventFilter{AfterSequence: 3})
		assert.Equal(t, []string{"b"}, ids)
		open, err = repo.Turns(ctx, key, agents.TurnFilter{OpenOnly: true})
		require.NoError(t, err)
		assert.Empty(t, open)
		end := now.Add(2 * time.Second)
		first.EndedAt = &end
		of, err := repo.Turns(ctx, key, agents.TurnFilter{WorkflowID: first.Run.WorkflowID})
		require.NoError(t, err)
		assert.Equal(t, []agents.Turn{first}, of)
	})

	t.Run("starting and ending a turn can be repeated", func(t *testing.T) {
		key := newKey()
		turn := start(t, key, "hello")
		require.NoError(t, repo.StartTurn(ctx, turn))
		require.NoError(t, repo.EndTurn(ctx, turn.Run, now, events("a")))
		require.NoError(t, repo.EndTurn(ctx, turn.Run, now, events("a")))
		require.NoError(t, repo.StartTurn(ctx, turn))

		ids, _ := stored(t, key, agents.EventFilter{})
		assert.Equal(t, []string{"a"}, ids)
		turns, err := repo.Turns(ctx, key, agents.TurnFilter{})
		require.NoError(t, err)
		assert.Len(t, turns, 1)
	})

	t.Run("replicas start and end turns at the same time", func(t *testing.T) {
		key := newKey()
		const messages = 6
		runs := make([]agents.RunKey, messages)
		for i := range runs {
			runs[i] = agents.RunKey{WorkflowID: newWorkflow(t), ExecID: workflow.NewExecID(1)}
		}
		var wg sync.WaitGroup
		for _, run := range runs {
			wg.Go(func() {
				assert.NoError(t, repo.StartTurn(ctx, agents.Turn{Conversation: key, Run: run, StartedAt: now}))
				assert.NoError(t, repo.EndTurn(ctx, run, now, events(run.ExecID.String()+"q", run.ExecID.String()+"a")))
			})
		}
		wg.Wait()

		ids, _ := stored(t, key, agents.EventFilter{})
		require.Len(t, ids, 2*messages)
		for i := 0; i < len(ids); i += 2 {
			assert.Equal(t, ids[i][:len(ids[i])-1]+"a", ids[i+1], "a question stays next to its answer")
		}
	})

	t.Run("a workflow that ends without an answer adds nothing", func(t *testing.T) {
		key := newKey()
		turn, other := start(t, key, "x"), start(t, key, "y")
		require.NoError(t, repo.DropTurns(ctx, turn.Run.WorkflowID, now))
		require.NoError(t, repo.EndTurn(ctx, turn.Run, now, events("late")))

		ids, _ := stored(t, key, agents.EventFilter{})
		assert.Empty(t, ids)
		open, err := repo.Turns(ctx, key, agents.TurnFilter{OpenOnly: true})
		require.NoError(t, err)
		assert.Equal(t, []agents.Turn{other}, open)
	})

	t.Run("a deleted conversation stays deleted", func(t *testing.T) {
		key := newKey()
		turn := start(t, key, "x")
		require.NoError(t, repo.DeleteSession(ctx, key))
		require.NoError(t, repo.EndTurn(ctx, turn.Run, now, events("a")))

		_, err := repo.FindSession(ctx, key)
		assert.ErrorIs(t, err, agents.ErrSessionNotFound)
	})

	t.Run("only idle conversations are cleaned up", func(t *testing.T) {
		old, used, open := newKey(), newKey(), newKey()
		run := agents.SessionKey{App: "app", User: "user", ID: workflow.NewID().String()}
		require.NoError(t, repo.CreateSession(ctx, agents.Session{Key: run, UpdatedAt: now.Add(-48 * time.Hour)}))
		past := func(key agents.SessionKey, end bool, at time.Time) {
			turn := agents.Turn{Conversation: key, Run: agents.RunKey{WorkflowID: newWorkflow(t), ExecID: workflow.NewExecID(1)}, StartedAt: now.Add(-48 * time.Hour)}
			require.NoError(t, repo.StartTurn(ctx, turn))
			if end {
				require.NoError(t, repo.EndTurn(ctx, turn.Run, at, events("a")))
			}
		}
		past(old, true, now.Add(-47*time.Hour))
		past(used, true, now)
		past(open, false, now)

		deleted, err := repo.DeleteIdleConversations(ctx, now.Add(-24*time.Hour))

		require.NoError(t, err)
		assert.Equal(t, int64(1), deleted)
		_, err = repo.FindSession(ctx, old)
		assert.ErrorIs(t, err, agents.ErrSessionNotFound)
		for _, key := range []agents.SessionKey{used, open, run} {
			_, err = repo.FindSession(ctx, key)
			assert.NoError(t, err)
		}
	})
}
