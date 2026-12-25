//go:build functional

package functional_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestIdempotencyStore_CheckAndSet_OneWinnerAtOnce(t *testing.T) {
	store := postgres.NewIdempotencyStore(setupTestPool(t))

	// Repeated, because the race needs two inserts to overlap.
	for range 20 {
		key := "race-" + uuid.NewString()
		var winners atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, existed := store.CheckAndSet(key, uuid.NewString(), time.Hour); !existed {
					winners.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()

		require.Equal(t, int32(1), winners.Load(), "exactly one caller may claim a key")
	}
}

func TestIdempotencyStore_CheckAndSet_TakesOverExpiredKey(t *testing.T) {
	store := postgres.NewIdempotencyStore(setupTestPool(t))
	key := "expired-" + uuid.NewString()
	require.NoError(t, store.Set(key, "wf-1", time.Millisecond))
	time.Sleep(10 * time.Millisecond)

	_, existed := store.CheckAndSet(key, "wf-2", time.Hour)
	existing, existedAgain := store.CheckAndSet(key, "wf-3", time.Hour)

	assert.False(t, existed)
	assert.True(t, existedAgain, "the key is in use again after it was taken over")
	assert.Equal(t, "wf-2", existing)
}

func TestIdempotencyStore_DeleteExpired(t *testing.T) {
	repotest.IdempotencyDeleteExpired(t, postgres.NewIdempotencyStore(setupTestPool(t)))
}
