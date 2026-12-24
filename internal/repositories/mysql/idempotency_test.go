package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestIdempotencyStore_CheckAndSet(t *testing.T) {
	db := openTestDB(t)
	store := mysql.NewIdempotencyStore(db)

	_, existedFirst := store.CheckAndSet("key-1", "wf-1", time.Hour)
	existingID, existedSecond := store.CheckAndSet("key-1", "wf-2", time.Hour)
	checked, found := store.Check("key-1")

	assert.False(t, existedFirst)
	assert.True(t, existedSecond)
	assert.Equal(t, "wf-1", existingID)
	assert.True(t, found)
	assert.Equal(t, "wf-1", checked)

	require.NoError(t, store.Set("key-2", "wf-3", time.Millisecond))
	time.Sleep(5 * time.Millisecond)
	_, existedAfterExpiry := store.CheckAndSet("key-2", "wf-4", time.Hour)
	takenOver, _ := store.Check("key-2")
	assert.False(t, existedAfterExpiry)
	assert.Equal(t, "wf-4", takenOver)

	require.NoError(t, store.Delete("key-1"))
	_, found = store.Check("key-1")
	assert.False(t, found)
}

func TestIdempotencyStore_DeleteExpired(t *testing.T) {
	repotest.IdempotencyDeleteExpired(t, mysql.NewIdempotencyStore(openTestDB(t)))
}
