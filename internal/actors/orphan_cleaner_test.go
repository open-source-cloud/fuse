package actors

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeOrphanRepo struct {
	workflows  []string
	awakeables []string
	broken     bool
}

func known(rows, ids []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !slices.Contains(rows, id) })
}

func (r *fakeOrphanRepo) KnownWorkflows(ids []string) ([]string, error) {
	if r.broken {
		return nil, errors.New("database not reachable")
	}
	return known(r.workflows, ids), nil
}

func (r *fakeOrphanRepo) KnownAwakeables(ids []string) ([]string, error) {
	return known(r.awakeables, ids), nil
}

// sweep runs one whole search over the store with objects written just now.
func sweep(t *testing.T, repo repositories.OrphanRepository, objects orphanObjects, age time.Duration) int {
	t.Helper()
	process := &cleanerProcess{claimProcess: claimProcess{log: &claimLog{}}}
	actor := &OrphanCleaner{age: age, store: repo, objects: objects, tracker: activity.NewTracker(&config.Config{})}
	actor.Process = process
	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupTickMsg{}))
	for process.scheduled == (cleanupBatchMsg{}) {
		require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupBatchMsg{}))
	}
	assert.Equal(t, cleanupTickMsg{}, process.scheduled)
	assert.Nil(t, actor.next, "the listing is closed")
	return actor.deleted
}

func put(t *testing.T, objects *objectstore.MemoryObjectStore, key string) string {
	t.Helper()
	require.NoError(t, objects.Put(context.Background(), key, []byte("{}")))
	return key
}

func TestOrphanCleaner_DeletesOnlyWhatNoRowPointsAt(t *testing.T) {
	objects := objectstore.NewMemoryObjectStore()
	repo := &fakeOrphanRepo{workflows: []string{uuid.NewString()}, awakeables: []string{uuid.NewString()}}
	kept := []string{
		put(t, objects, "workflows/"+repo.workflows[0]+"/output.json"),
		put(t, objects, "awakeables/"+repo.awakeables[0]+"/result.json"),
		put(t, objects, "workflows/not-an-id/notes.txt"),
		put(t, objects, "files/"+uuid.NewString()+"/report.pdf"),
		put(t, objects, "schemas/"+uuid.NewString()+"/v1/definition.json"),
	}
	gone := make([]string, 0, 2+2*cleanupBatchSize)
	gone = append(gone,
		// An id of the other table does not count.
		put(t, objects, "workflows/"+repo.awakeables[0]+"/output.json"),
		put(t, objects, "awakeables/"+uuid.NewString()+"/result.json"),
	)
	for range 2 * cleanupBatchSize {
		gone = append(gone, put(t, objects, "workflows/"+uuid.NewString()+"/journal/1/input.json"))
	}

	assert.Equal(t, len(gone), sweep(t, repo, objects, time.Nanosecond))

	for _, key := range kept {
		exists, _ := objects.Exists(context.Background(), key)
		assert.True(t, exists, key)
	}
	for _, key := range gone {
		exists, _ := objects.Exists(context.Background(), key)
		assert.False(t, exists, key)
	}
}

func TestOrphanCleaner_KeepsRecentPayloads(t *testing.T) {
	objects := objectstore.NewMemoryObjectStore()
	key := put(t, objects, "workflows/"+uuid.NewString()+"/output.json")

	assert.Zero(t, sweep(t, &fakeOrphanRepo{}, objects, time.Hour))

	exists, _ := objects.Exists(context.Background(), key)
	assert.True(t, exists, "its row may be on the way")
}

func TestOrphanCleaner_DeletesNothingWhenTheDatabaseFails(t *testing.T) {
	objects := objectstore.NewMemoryObjectStore()
	key := put(t, objects, "workflows/"+uuid.NewString()+"/output.json")

	assert.Zero(t, sweep(t, &fakeOrphanRepo{broken: true}, objects, time.Nanosecond))

	exists, _ := objects.Exists(context.Background(), key)
	assert.True(t, exists)
}

func TestNewOrphanCleanerFactory_OffWithoutAgeOrDatabase(t *testing.T) {
	on := &config.Config{ObjectStore: config.ObjectStoreConfig{OrphanAge: config.MinOrphanAge}}
	objects := objectstore.NewMemoryObjectStore()

	assert.Nil(t, NewOrphanCleanerFactory(&config.Config{}, &fakeOrphanRepo{}, objects, nil).Factory)
	assert.Nil(t, NewOrphanCleanerFactory(on, nil, objects, nil).Factory)
	assert.NotNil(t, NewOrphanCleanerFactory(on, &fakeOrphanRepo{}, objects, nil).Factory)
}
