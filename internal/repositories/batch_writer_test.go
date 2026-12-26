package repositories

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	testParents  = &Insert{Head: "parents", Row: "(?)"}
	testChildren = &Insert{Head: "children", Row: "(?, ?)"}
	errRefused   = errors.New("refused")
	errLost      = errors.New("connection lost")
)

// slowCommits takes a second for each commit, and fails one with the value "bad" or "lost" in it.
type slowCommits struct {
	mu   sync.Mutex
	made [][]Write
}

func (c *slowCommits) commit(writes []Write) error {
	time.Sleep(time.Second)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.made = append(c.made, writes)
	for _, write := range writes {
		switch write[0].Values[0] {
		case "bad":
			return errRefused
		case "lost":
			return errLost
		}
	}
	return nil
}

// writeAll writes each value at the same time and returns the error of each.
func writeAll(writer *BatchWriter, values ...any) map[any]error {
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := map[any]error{}
	for _, value := range values {
		wg.Go(func() {
			err := writer.Write(Write{{Into: testParents, Values: []any{value}}})
			mu.Lock()
			defer mu.Unlock()
			errs[value] = err
		})
		synctest.Wait() // keeps the order
	}
	wg.Wait()
	return errs
}

func newTestWriter(lanes int) (*BatchWriter, *slowCommits) {
	commits := &slowCommits{}
	return NewBatchWriter(lanes, commits.commit, func(err error) bool { return errors.Is(err, errRefused) }), commits
}

func TestBatchWriter_JoinsWhatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writer, commits := newTestWriter(1)
		start := time.Now()

		errs := writeAll(writer, "a", "b", "c", "d")

		assert.Equal(t, map[any]error{"a": nil, "b": nil, "c": nil, "d": nil}, errs)
		require.Len(t, commits.made, 2, "the first alone, then the ones that waited for it")
		assert.Len(t, commits.made[1], 3)
		assert.Equal(t, 2*time.Second, time.Since(start))
		synctest.Wait()
		assert.Zero(t, writer.running)
	})
}

func TestBatchWriter_ABadWriteFailsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writer, _ := newTestWriter(1)

		errs := writeAll(writer, "first", "a", "bad", "b")

		assert.Equal(t, map[any]error{"first": nil, "a": nil, "bad": errRefused, "b": nil}, errs)
	})
}

func TestBatchWriter_ALostConnectionFailsTheWholeBatchOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writer, commits := newTestWriter(1)

		errs := writeAll(writer, "first", "a", "lost", "b")

		assert.Equal(t, map[any]error{"first": nil, "a": errLost, "lost": errLost, "b": errLost}, errs)
		assert.Len(t, commits.made, 2, "nothing is written a second time")
	})
}

func TestBatchWriter_BoundsLanesAndBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writer, commits := newTestWriter(2)
		values := make([]any, 2+maxBatchWrites+1)
		for i := range values {
			values[i] = i
		}

		writeAll(writer, values...)

		require.Len(t, commits.made, 4)
		sizes := []int{len(commits.made[2]), len(commits.made[3])}
		assert.ElementsMatch(t, []int{maxBatchWrites, 1}, sizes)
	})
}

func TestBatchWriter_BoundsTheBytesOfABatch(t *testing.T) {
	writer, _ := newTestWriter(1)
	large := Write{{Into: testParents, Values: []any{make([]byte, maxBatchBytes*2/3)}}}
	writer.running = 1
	writer.waiting = []*waitingWrite{{write: large}, {write: large}}

	assert.Len(t, writer.next(0), 1)
	assert.Len(t, writer.next(0), 1)
	assert.Empty(t, writer.next(0))
}

func TestJoinRows(t *testing.T) {
	writes := []Write{
		{{Into: testChildren, Values: []any{"a", 1, "a", 2}}, {Into: testParents, Values: []any{"a"}}},
		{{Into: testParents, Values: []any{"b"}}, {Into: testChildren, Values: []any{"b", 1}}},
	}

	joined := JoinRows(writes, []*Insert{testParents, testChildren}, 2)

	assert.Equal(t, []Rows{
		{Into: testParents, Values: []any{"a", "b"}},
		{Into: testChildren, Values: []any{"a", 1, "a", 2}},
		{Into: testChildren, Values: []any{"b", 1}},
	}, joined)
}

func TestLaneLimit_FollowsTheDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limit := newLaneLimit(4)
		commits := func(n int, took time.Duration, waiting bool) {
			for range n {
				time.Sleep(laneStep)
				limit.committed(took, waiting)
			}
		}

		commits(10, 2*time.Millisecond, true)
		assert.Equal(t, 4, limit.now, "a fast database gets all lanes")
		commits(1, 20*time.Millisecond, true)
		assert.Equal(t, 3, limit.now)
		commits(10, 20*time.Millisecond, true)
		assert.Equal(t, fewestLanes, limit.now)
		commits(10, 2*time.Millisecond, false)
		assert.Equal(t, fewestLanes, limit.now, "nothing waits for another lane")
		commits(10, 4*time.Millisecond, true)
		assert.Equal(t, 4, limit.now)

		commits(int(2*laneWindow/laneStep)+10, 20*time.Millisecond, true)
		assert.Equal(t, 4, limit.now, "a database that is always this slow is not full")
	})
}

func TestLaneLimit_ChangesOneStepAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limit := newLaneLimit(8)
		limit.committed(time.Millisecond, true)
		for range 100 {
			limit.committed(time.Second, true)
		}

		assert.Equal(t, 7, limit.now)
	})
}

func TestLaneLimit_OneLaneStaysOne(t *testing.T) {
	limit := newLaneLimit(1)
	limit.committed(time.Millisecond, true)
	limit.committed(time.Second, true)

	assert.Equal(t, 1, limit.now)
}
