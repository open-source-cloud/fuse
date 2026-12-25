package repotest

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

// SlotStores holds the repositories that the slot suite uses.
type SlotStores struct {
	Slots repositories.SlotRepository
	// SaveWorkflow stores a new untriggered workflow.
	SaveWorkflow func(t *testing.T, id string)
	// EndWorkflow stores the end of a workflow. It is nil for a store that does not read workflows.
	EndWorkflow func(t *testing.T, id string)
	// Claims is nil for a store without replicas.
	Claims repositories.ClaimRepository
	// AgeWorkflows makes all workflows look created and claimed an hour ago.
	AgeWorkflows func(t *testing.T)
	// AgeQueue makes the workflows in the queue look as if they had entered it that much earlier.
	AgeQueue func(t *testing.T, by time.Duration)
}

type slotSuite struct{ SlotStores }

const slotSchema = "orders"

// Slots runs the tests every SlotRepository must pass. open returns empty stores.
func Slots(t *testing.T, open func(t *testing.T) SlotStores) {
	t.Helper()
	for name, test := range map[string]func(*slotSuite, *testing.T){
		"each key has its own limit":                (*slotSuite).limitPerKey,
		"the queue is first in, first out":          (*slotSuite).fifo,
		"a higher priority goes first":              (*slotSuite).priority,
		"a low priority gets its turn":              (*slotSuite).lowPriorityWaited,
		"asking again changes nothing":              (*slotSuite).acquireAgain,
		"take does not wait":                        (*slotSuite).take,
		"leave only removes who waits":              (*slotSuite).leave,
		"a schema without a limit admits everybody": (*slotSuite).limitRemoved,
		"replicas never pass the limit together":    (*slotSuite).concurrentReplicas,
		"an ended workflow does not hold its slot":  (*slotSuite).endedWithoutRelease,
		"the sweep leaves waiting workflows alone":  (*slotSuite).sweep,
	} {
		t.Run(name, func(t *testing.T) { test(&slotSuite{open(t)}, t) })
	}
}

// acquire asks for a slot under a limit of 1.
func (s *slotSuite) acquire(t *testing.T, id, key string) bool {
	t.Helper()
	s.SaveWorkflow(t, id)
	ok, err := s.Slots.Acquire(repositories.SlotRequest{WorkflowID: id, SchemaID: slotSchema, Key: key, Limit: 1})
	require.NoError(t, err)
	return ok
}

func (s *slotSuite) admit(t *testing.T, limit int) []string {
	t.Helper()
	ids, err := s.Slots.Admit("node", slotSchema, limit)
	require.NoError(t, err)
	return ids
}

func (s *slotSuite) limitPerKey(t *testing.T) {
	assert.True(t, s.acquire(t, "a1", "a"))
	assert.False(t, s.acquire(t, "a2", "a"), "the same key shares the limit")
	assert.True(t, s.acquire(t, "b1", "b"), "another key has its own")
	assert.True(t, s.acquire(t, "A1", "A"), "keys are case sensitive")

	require.NoError(t, s.Slots.Release("b1"))
	assert.Empty(t, s.admit(t, 1), "the slot of b is not for a")
	require.NoError(t, s.Slots.Release("a1"))
	assert.Equal(t, []string{"a2"}, s.admit(t, 1))
}

func (s *slotSuite) fifo(t *testing.T) {
	require.True(t, s.acquire(t, "1", ""))
	for _, id := range []string{"4", "3", "2"} {
		require.False(t, s.acquire(t, id, ""))
	}
	schemas, err := s.Slots.SchemasWaiting()
	require.NoError(t, err)
	assert.Equal(t, []string{slotSchema}, schemas)

	require.NoError(t, s.Slots.Release("1"))
	assert.False(t, s.acquire(t, "5", ""), "a new workflow does not pass those that wait")
	for _, want := range []string{"4", "3", "2", "5"} {
		require.Equal(t, []string{want}, s.admit(t, 1))
		require.NoError(t, s.Slots.Release(want))
	}
	assert.Empty(t, s.admit(t, 1))
	schemas, err = s.Slots.SchemasWaiting()
	require.NoError(t, err)
	assert.Empty(t, schemas)
}

func (s *slotSuite) acquireWithPriority(t *testing.T, id string, priority int) bool {
	t.Helper()
	s.SaveWorkflow(t, id)
	ok, err := s.Slots.Acquire(repositories.SlotRequest{WorkflowID: id, SchemaID: slotSchema, Limit: 1, Priority: priority})
	require.NoError(t, err)
	return ok
}

// admitInOrder ends the running workflow and admits the next one, until the queue is empty.
func (s *slotSuite) admitInOrder(t *testing.T, running string) []string {
	t.Helper()
	var order []string
	for {
		require.NoError(t, s.Slots.Release(running))
		ids := s.admit(t, 1)
		if len(ids) == 0 {
			return order
		}
		require.Len(t, ids, 1)
		running = ids[0]
		order = append(order, running)
	}
}

func (s *slotSuite) priority(t *testing.T) {
	require.True(t, s.acquireWithPriority(t, "running", -5), "a free slot needs no priority")
	for _, wf := range []struct {
		id       string
		priority int
	}{{"low", -10}, {"normal-1", 0}, {"high-1", 10}, {"normal-2", 0}, {"high-2", 10}} {
		require.False(t, s.acquireWithPriority(t, wf.id, wf.priority))
	}
	assert.Equal(t, []string{"high-1", "high-2", "normal-1", "normal-2", "low"}, s.admitInOrder(t, "running"))
}

func (s *slotSuite) lowPriorityWaited(t *testing.T) {
	require.True(t, s.acquireWithPriority(t, "running", 0))
	require.False(t, s.acquireWithPriority(t, "low", -10))
	s.AgeQueue(t, 31*time.Minute)
	require.False(t, s.acquireWithPriority(t, "high", 20))
	require.False(t, s.acquireWithPriority(t, "higher", 30))
	assert.Equal(t, []string{"higher", "low", "high"}, s.admitInOrder(t, "running"),
		"it waited 31 minutes, so it goes before a priority up to 21 points above its own")
}

func (s *slotSuite) acquireAgain(t *testing.T) {
	require.True(t, s.acquire(t, "1", ""))
	require.False(t, s.acquire(t, "2", ""))
	again := func(id string) bool {
		ok, err := s.Slots.Acquire(repositories.SlotRequest{WorkflowID: id, SchemaID: slotSchema, Limit: 1})
		require.NoError(t, err)
		return ok
	}
	assert.True(t, again("1"))
	assert.False(t, again("2"))

	require.NoError(t, s.Slots.Release("1"))
	require.Equal(t, []string{"2"}, s.admit(t, 1))
	assert.True(t, again("2"), "an admitted workflow finds its slot")
}

func (s *slotSuite) take(t *testing.T) {
	require.True(t, s.acquire(t, "1", ""))
	s.SaveWorkflow(t, "2")
	req := repositories.SlotRequest{WorkflowID: "2", SchemaID: slotSchema, Limit: 1}
	require.NoError(t, s.Slots.Take(req))
	require.NoError(t, s.Slots.Take(req))
	require.False(t, s.acquire(t, "3", ""))

	require.NoError(t, s.Slots.Release("1"))
	assert.Empty(t, s.admit(t, 1), "the taken slot counts")
	require.NoError(t, s.Slots.Release("2"))
	assert.Equal(t, []string{"3"}, s.admit(t, 1))
}

func (s *slotSuite) leave(t *testing.T) {
	require.True(t, s.acquire(t, "1", ""))
	require.False(t, s.acquire(t, "2", ""))
	for id, want := range map[string]bool{"1": false, "2": true, "unknown": false} {
		left, err := s.Slots.Leave("node", id)
		require.NoError(t, err)
		assert.Equal(t, want, left, id)
	}
	if s.Claims != nil {
		require.NoError(t, s.Claims.Heartbeat("node", "localhost", 1))
		owned, err := s.Claims.ClaimWorkflow("other", "2")
		require.NoError(t, err)
		assert.False(t, owned, "the replica that took it out of the queue owns it")
	}
	require.NoError(t, s.Slots.Release("1"))
	require.NoError(t, s.Slots.Release("1"), "a second release is harmless")
	assert.Empty(t, s.admit(t, 1))
}

func (s *slotSuite) limitRemoved(t *testing.T) {
	require.True(t, s.acquire(t, "1", ""))
	require.False(t, s.acquire(t, "2", ""))
	require.False(t, s.acquire(t, "3", ""))
	assert.Equal(t, []string{"2", "3"}, s.admit(t, 0))
}

func (s *slotSuite) concurrentReplicas(t *testing.T) {
	const limit, total = 3, 30
	for i := range total {
		s.SaveWorkflow(t, fmt.Sprintf("wf-%02d", i))
	}
	var running, finished atomic.Int64
	run := func(id string) {
		assert.LessOrEqual(t, running.Add(1), int64(limit))
		time.Sleep(2 * time.Millisecond)
		running.Add(-1)
		finished.Add(1)
		assert.NoError(t, s.Slots.Release(id))
	}

	var wg sync.WaitGroup
	for i := range total {
		wg.Go(func() {
			id := fmt.Sprintf("wf-%02d", i)
			ok, err := s.Slots.Acquire(repositories.SlotRequest{WorkflowID: id, SchemaID: slotSchema, Key: "a", Limit: limit})
			if assert.NoError(t, err) && ok {
				run(id)
			}
		})
	}
	deadline := time.Now().Add(30 * time.Second)
	for range 3 {
		wg.Go(func() {
			for finished.Load() < total && time.Now().Before(deadline) {
				ids, err := s.Slots.Admit("node", slotSchema, limit)
				assert.NoError(t, err)
				for _, id := range ids {
					wg.Go(func() { run(id) })
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
	wg.Wait()

	assert.EqualValues(t, total, finished.Load(), "every workflow runs once")
}

func (s *slotSuite) endedWithoutRelease(t *testing.T) {
	if s.EndWorkflow == nil {
		t.Skip("this store does not outlive the process that must release")
	}
	require.True(t, s.acquire(t, "1", ""))
	require.False(t, s.acquire(t, "2", ""))
	s.EndWorkflow(t, "1")
	assert.Equal(t, []string{"2"}, s.admit(t, 1))
}

func (s *slotSuite) sweep(t *testing.T) {
	if s.Claims == nil {
		t.Skip("this store has no replicas")
	}
	require.True(t, s.acquire(t, "1", ""))
	require.False(t, s.acquire(t, "2", ""))
	s.AgeWorkflows(t)

	claimed, err := s.Claims.ClaimWorkflows("other", 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1, "only the one with a slot was cut off")
	assert.Equal(t, "1", claimed[0].WorkflowID)
}
