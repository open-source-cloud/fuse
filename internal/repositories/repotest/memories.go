package repotest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Memories checks what agents remember about a person or thing.
func Memories(t *testing.T, repo repositories.AgentRepository) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	newKey := func() agents.MemoryKey {
		return agents.MemoryKey{Environment: "prod", SchemaID: "support", ID: workflow.NewID().String()}
	}
	memory := func(text string, at time.Time) agents.Memory {
		return agents.Memory{EventID: workflow.NewID().String(), Author: "user", At: at, Text: text}
	}
	recalled := func(t *testing.T, key agents.MemoryKey, limit int) []string {
		t.Helper()
		found, err := repo.Recall(ctx, key, limit)
		require.NoError(t, err)
		texts := make([]string, 0, len(found))
		for _, m := range found {
			texts = append(texts, m.Text)
		}
		return texts
	}

	t.Run("the latest memories come first", func(t *testing.T) {
		key := newKey()
		question, answer, later := memory("olá, sou a Ana 👋", now), memory("hi Ana", now), memory("later", now.Add(time.Second))
		require.NoError(t, repo.Remember(ctx, key, []agents.Memory{later}))
		require.NoError(t, repo.Remember(ctx, key, []agents.Memory{question, answer}))

		all, err := repo.Recall(ctx, key, 10)

		require.NoError(t, err)
		assert.Equal(t, []agents.Memory{later, answer, question}, all)
		assert.Equal(t, []string{"later"}, recalled(t, key, 1))
	})

	t.Run("remembering can be repeated", func(t *testing.T) {
		key := newKey()
		first, second := memory("first", now), memory("second", now.Add(time.Second))
		require.NoError(t, repo.Remember(ctx, key, []agents.Memory{first}))
		require.NoError(t, repo.Remember(ctx, key, []agents.Memory{first, second}))

		assert.Equal(t, []string{"second", "first"}, recalled(t, key, 10))
	})

	t.Run("a memory belongs to one environment, schema and id", func(t *testing.T) {
		key := newKey()
		require.NoError(t, repo.Remember(ctx, key, []agents.Memory{memory("x", now)}))

		for _, other := range []agents.MemoryKey{
			{Environment: "test", SchemaID: key.SchemaID, ID: key.ID},
			{Environment: key.Environment, SchemaID: "sales", ID: key.ID},
			newKey(),
		} {
			assert.Empty(t, recalled(t, other, 10))
			deleted, err := repo.Forget(ctx, other)
			require.NoError(t, err)
			assert.Zero(t, deleted)
		}
		assert.Equal(t, []string{"x"}, recalled(t, key, 10))
	})

	t.Run("memories are forgotten together or by age", func(t *testing.T) {
		key, other := newKey(), newKey()
		require.NoError(t, repo.Remember(ctx, key, []agents.Memory{memory("a", now), memory("b", now)}))
		require.NoError(t, repo.Remember(ctx, other, []agents.Memory{memory("old", now.Add(-48*time.Hour)), memory("new", now)}))

		deleted, err := repo.Forget(ctx, key)
		require.NoError(t, err)
		assert.Equal(t, int64(2), deleted)
		assert.Empty(t, recalled(t, key, 10))

		deleted, err = repo.ForgetOlder(ctx, now.Add(-24*time.Hour))
		require.NoError(t, err)
		assert.Equal(t, int64(1), deleted)
		assert.Equal(t, []string{"new"}, recalled(t, other, 10))
	})
}
