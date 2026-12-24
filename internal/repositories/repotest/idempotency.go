package repotest

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/idempotency"
)

// IdempotencyDeleteExpired checks that only expired keys are deleted, and that a key taken over
// while a cleanup runs still has exactly one winner.
func IdempotencyDeleteExpired(t *testing.T, store idempotency.Store) {
	deleter, ok := store.(idempotency.ExpiredDeleter)
	require.True(t, ok)
	deleteAll := func(t *testing.T) (total int) {
		t.Helper()
		for {
			found, err := deleter.DeleteExpired(10)
			require.NoError(t, err)
			if found == 0 {
				return total
			}
			total += found
		}
	}
	expired := func(t *testing.T, n int) []string {
		t.Helper()
		keys := make([]string, n)
		for i := range keys {
			keys[i] = fmt.Sprintf("cleanup-%s", uuid.NewString())
			require.NoError(t, store.Set(keys[i], "wf-old", time.Millisecond))
		}
		time.Sleep(10 * time.Millisecond)
		return keys
	}

	t.Run("deletes only what expired", func(t *testing.T) {
		deleteAll(t)
		valid := "cleanup-" + uuid.NewString()
		require.NoError(t, store.Set(valid, "wf-1", time.Hour))
		expired(t, 25)

		assert.Equal(t, 25, deleteAll(t))
		_, found := store.Check(valid)
		assert.True(t, found)
	})

	t.Run("keeps a key taken over at the same moment", func(t *testing.T) {
		keys := expired(t, 60)
		winners := make([]atomic.Int32, len(keys))
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i, key := range keys {
					if _, existed := store.CheckAndSet(key, uuid.NewString(), time.Hour); !existed {
						winners[i].Add(1)
					}
				}
			}()
		}
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 20 {
					_, err := deleter.DeleteExpired(10)
					assert.NoError(t, err)
				}
			}()
		}
		wg.Wait()

		for i, key := range keys {
			assert.Equal(t, int32(1), winners[i].Load(), "exactly one caller may claim a key")
			_, found := store.Check(key)
			assert.True(t, found, "a key in use is not deleted")
		}
	})
}
