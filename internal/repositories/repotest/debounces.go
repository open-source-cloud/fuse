package repotest

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

// DebounceStores holds the repositories that the debounce suite uses.
type DebounceStores struct {
	Debounces repositories.DebounceRepository
	// SaveWorkflow stores a new untriggered workflow.
	SaveWorkflow func(t *testing.T, id string)
	// AgeWindows makes the open windows look as if all of their events had come that much earlier.
	AgeWindows func(t *testing.T, by time.Duration)
	// OrdersBySave is false for a store that only knows the order in which workflows join.
	OrdersBySave bool
	// Claims is nil for a store without replicas.
	Claims repositories.ClaimRepository
	// AgeWorkflows makes all workflows look created and claimed an hour ago.
	AgeWorkflows func(t *testing.T)
}

type debounceSuite struct{ DebounceStores }

const (
	debounceWait    = 10 * time.Minute
	debounceMaxWait = 25 * time.Minute
)

// Debounces runs the tests every DebounceRepository must pass. open returns empty stores.
func Debounces(t *testing.T, open func(t *testing.T) DebounceStores) {
	t.Helper()
	for name, test := range map[string]func(*debounceSuite, *testing.T){
		"the latest event of a key runs":           (*debounceSuite).latestRuns,
		"each event starts the wait again":         (*debounceSuite).waitsAgain,
		"it does not wait longer than the maximum": (*debounceSuite).maxWait,
		"asking again changes nothing":             (*debounceSuite).joinAgain,
		"an older event that comes late is joined": (*debounceSuite).lateEvent,
		"leave closes the window":                  (*debounceSuite).leave,
		"replicas run one workflow of a burst":     (*debounceSuite).concurrentReplicas,
		"the sweep leaves waiting workflows alone": (*debounceSuite).sweep,
	} {
		t.Run(name, func(t *testing.T) { test(&debounceSuite{open(t)}, t) })
	}
}

func debounceRequest(id, key string) repositories.DebounceRequest {
	return repositories.DebounceRequest{WorkflowID: id, SchemaID: slotSchema, Key: key, Wait: debounceWait, MaxWait: debounceMaxWait}
}

// join saves the workflow, which must wait, and returns the one it replaced.
func (s *debounceSuite) join(t *testing.T, id, key string) string {
	t.Helper()
	s.SaveWorkflow(t, id)
	state, replaced, err := s.Debounces.Join("node", debounceRequest(id, key))
	require.NoError(t, err)
	require.Equal(t, repositories.DebounceWaits, state)
	return replaced
}

func (s *debounceSuite) requireState(t *testing.T, id string, want repositories.DebounceState, joinedInto string) {
	t.Helper()
	state, replaced, err := s.Debounces.Join("node", debounceRequest(id, "a"))
	require.NoError(t, err)
	require.Equal(t, want, state, id)
	require.Empty(t, replaced, id)
	into, err := s.Debounces.JoinedInto(id)
	require.NoError(t, err)
	require.Equal(t, joinedInto, into, id)
}

func (s *debounceSuite) closed(t *testing.T) []string {
	t.Helper()
	workflows, err := s.Debounces.Close("node")
	require.NoError(t, err)
	ids := make([]string, 0, len(workflows))
	for _, wf := range workflows {
		require.Equal(t, slotSchema, wf.SchemaID)
		ids = append(ids, wf.WorkflowID)
	}
	slices.Sort(ids)
	return ids
}

func (s *debounceSuite) requireOpen(t *testing.T, want bool) {
	t.Helper()
	open, err := s.Debounces.AnyOpen()
	require.NoError(t, err)
	require.Equal(t, want, open)
}

func (s *debounceSuite) latestRuns(t *testing.T) {
	s.requireOpen(t, false)
	assert.Empty(t, s.join(t, "a1", "a"))
	assert.Empty(t, s.join(t, "b1", "b"), "another key has its own window")
	assert.Empty(t, s.join(t, "A1", "A"), "keys are case sensitive")
	assert.Equal(t, "a1", s.join(t, "a2", "a"))
	assert.Equal(t, "a2", s.join(t, "a3", "a"))
	assert.Empty(t, s.closed(t), "nothing is due")
	s.requireOpen(t, true)

	s.AgeWindows(t, debounceWait)
	assert.Equal(t, []string{"A1", "a3", "b1"}, s.closed(t))
	assert.Empty(t, s.closed(t), "a window closes once")
	s.requireOpen(t, false)
	s.requireState(t, "a1", repositories.DebounceJoined, "a3")
	s.requireState(t, "a2", repositories.DebounceJoined, "a3")
	s.requireState(t, "a3", repositories.DebounceReady, "")

	assert.Empty(t, s.join(t, "a4", "a"), "the next event opens a new window")
	s.requireState(t, "a1", repositories.DebounceJoined, "a3")
}

func (s *debounceSuite) waitsAgain(t *testing.T) {
	s.join(t, "a1", "a")
	s.AgeWindows(t, 9*time.Minute)
	s.join(t, "a2", "a")
	s.AgeWindows(t, 9*time.Minute)
	assert.Empty(t, s.closed(t))
	s.AgeWindows(t, time.Minute)
	assert.Equal(t, []string{"a2"}, s.closed(t))
}

func (s *debounceSuite) maxWait(t *testing.T) {
	s.join(t, "a1", "a")
	for _, id := range []string{"a2", "a3"} {
		s.AgeWindows(t, 9*time.Minute)
		s.join(t, id, "a")
	}
	s.AgeWindows(t, 6*time.Minute)
	assert.Empty(t, s.closed(t), "24 minutes after the first event")
	s.AgeWindows(t, time.Minute)
	assert.Equal(t, []string{"a3"}, s.closed(t), "25 minutes after the first event, 7 after the last")
}

func (s *debounceSuite) joinAgain(t *testing.T) {
	s.join(t, "a1", "a")
	s.AgeWindows(t, 9*time.Minute)
	s.requireState(t, "a1", repositories.DebounceWaits, "")
	s.AgeWindows(t, time.Minute)
	assert.Equal(t, []string{"a1"}, s.closed(t), "a restart does not start the wait again")
	s.requireState(t, "a1", repositories.DebounceReady, "")
}

func (s *debounceSuite) lateEvent(t *testing.T) {
	if !s.OrdersBySave {
		t.Skip("this store takes the order of joining")
	}
	s.SaveWorkflow(t, "old")
	s.join(t, "new", "a")
	s.AgeWindows(t, 9*time.Minute)
	s.requireState(t, "old", repositories.DebounceJoined, "new")
	s.AgeWindows(t, time.Minute)
	assert.Equal(t, []string{"new"}, s.closed(t))
}

func (s *debounceSuite) leave(t *testing.T) {
	s.join(t, "a1", "a")
	s.join(t, "a2", "a")
	for id, want := range map[string]bool{"a1": false, "a2": true, "unknown": false} {
		left, err := s.Debounces.Leave("node", id)
		require.NoError(t, err)
		assert.Equal(t, want, left, id)
	}
	left, err := s.Debounces.Leave("node", "a2")
	require.NoError(t, err)
	assert.False(t, left, "it no longer waits")
	s.requireState(t, "a1", repositories.DebounceJoined, "a2")
	s.AgeWindows(t, debounceWait)
	assert.Empty(t, s.closed(t))
	assert.Empty(t, s.join(t, "a3", "a"))
}

func (s *debounceSuite) concurrentReplicas(t *testing.T) {
	const total = 30
	ids := make([]string, total)
	for i := range ids {
		ids[i] = fmt.Sprintf("wf-%02d", i)
		s.SaveWorkflow(t, ids[i])
	}
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		ended = map[string]int{}
	)
	for _, id := range ids {
		wg.Go(func() {
			state, replaced, err := s.Debounces.Join("node", debounceRequest(id, "a"))
			if !assert.NoError(t, err) {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if state == repositories.DebounceJoined {
				ended[id]++
			}
			if replaced != "" {
				ended[replaced]++
			}
		})
	}
	wg.Wait()
	s.AgeWindows(t, debounceWait)

	var started []string
	for range 3 {
		wg.Go(func() {
			workflows, err := s.Debounces.Close("node")
			assert.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			for _, wf := range workflows {
				started = append(started, wf.WorkflowID)
			}
		})
	}
	wg.Wait()

	require.Len(t, started, 1)
	if s.OrdersBySave {
		assert.Equal(t, ids[total-1], started[0])
	}
	assert.Len(t, ended, total-1)
	for id, times := range ended {
		assert.Equal(t, 1, times, id)
		assert.NotEqual(t, started[0], id)
	}
}

func (s *debounceSuite) sweep(t *testing.T) {
	if s.Claims == nil {
		t.Skip("this store has no replicas")
	}
	sweep := func() []string {
		claimed, err := s.Claims.ClaimWorkflows("other", 10)
		require.NoError(t, err)
		ids := make([]string, len(claimed))
		for i, wf := range claimed {
			ids[i] = wf.WorkflowID
		}
		return ids
	}
	s.join(t, "a1", "a")
	s.join(t, "a2", "a")
	s.AgeWorkflows(t)
	assert.Equal(t, []string{"a1"}, sweep(), "the replica that had to end it is gone")

	s.AgeWindows(t, debounceWait)
	require.Equal(t, []string{"a2"}, s.closed(t))
	s.AgeWorkflows(t)
	assert.Contains(t, sweep(), "a2", "the replica that had to start it is gone")
}
