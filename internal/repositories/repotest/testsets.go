package repotest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/testset"
	"github.com/open-source-cloud/fuse/pkg/uuid"
)

// TestSets checks an empty TestSetRepository.
func TestSets(t *testing.T, repo repositories.TestSetRepository) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	hash := func(s string) string { return (s + strings.Repeat("0", 64))[:64] }
	newSet := func(t *testing.T, id string) *testset.TestSet {
		t.Helper()
		s := &testset.TestSet{
			ID: id, Name: "Pedidos de João", SchemaID: "sort-mail", Step: "classify", MocksHash: hash("m"), UpdatedAt: now,
			Checks: []testset.Check{
				{Name: "topic", Field: "output.label", Kind: testset.CheckLabel},
				{Name: "amount", Field: "output.amount", Kind: testset.CheckNumber, Tolerance: 0.01},
			},
		}
		require.NoError(t, repo.SaveSet(s))
		s.CreatedAt = now
		return s
	}
	examples := []testset.ExampleRef{{ID: "z", Hash: hash("1")}, {ID: "a", Hash: hash("2")}, {ID: "Z", Hash: hash("3")}}
	newRun := func(t *testing.T, setID string) *testset.Run {
		t.Helper()
		run := &testset.Run{ID: uuid.V7(), TestSetID: setID, Name: "first", Status: testset.RunRunning, SchemaVersion: 3, PlanHash: hash("p"), CreatedAt: now}
		require.NoError(t, repo.CreateRun(run, examples))
		return run
	}

	t.Run("save, replace, list and delete a set", func(t *testing.T) {
		b, a := newSet(t, "set-b"), newSet(t, "set-a")

		got, err := repo.FindSet("set-b")
		require.NoError(t, err)
		assert.Equal(t, b, got)

		b.Name, b.Step, b.UpdatedAt = "Other", "", now.Add(time.Hour)
		b.Checks = []testset.Check{{Name: "amount", Field: "x.y", Kind: testset.CheckEquals}}
		require.NoError(t, repo.SaveSet(b))
		list, err := repo.ListSets()
		require.NoError(t, err)
		assert.Equal(t, []*testset.TestSet{a, b}, list)

		run := newRun(t, "set-b")
		require.NoError(t, repo.DeleteSet("set-b"))
		_, err = repo.FindSet("set-b")
		assert.ErrorIs(t, err, testset.ErrNotFound)
		_, err = repo.FindRun(run.ID)
		assert.ErrorIs(t, err, testset.ErrNotFound)
		assert.ErrorIs(t, repo.DeleteSet("set-b"), testset.ErrNotFound)
	})

	t.Run("examples keep their order and are replaced by id", func(t *testing.T) {
		newSet(t, "examples")
		require.NoError(t, repo.SaveExamples("examples", examples))
		require.NoError(t, repo.SaveExamples("examples", []testset.ExampleRef{{ID: "new", Hash: hash("4")}, {ID: "z", Hash: hash("5")}}))

		got, err := repo.ListExamples("examples")
		require.NoError(t, err)
		assert.Equal(t, []testset.ExampleRef{{ID: "z", Hash: hash("5")}, examples[1], examples[2], {ID: "new", Hash: hash("4")}}, got)

		require.NoError(t, repo.DeleteExample("examples", "a"))
		assert.ErrorIs(t, repo.DeleteExample("examples", "a"), testset.ErrNotFound)
		assert.ErrorIs(t, repo.SaveExamples("no-set", examples), testset.ErrNotFound)
	})

	t.Run("many examples", func(t *testing.T) {
		newSet(t, "many")
		many := make([]testset.ExampleRef, testset.MaxExamples)
		for i := range many {
			many[i] = testset.ExampleRef{ID: fmt.Sprintf("e%d", i), Hash: hash(fmt.Sprint(i, "x"))}
		}
		require.NoError(t, repo.SaveExamples("many", many))
		run := &testset.Run{ID: uuid.V7(), TestSetID: "many", Status: testset.RunRunning, PlanHash: hash("p"), CreatedAt: now}
		require.NoError(t, repo.CreateRun(run, many))

		results, err := repo.ListResults(run.ID)

		require.NoError(t, err)
		require.Len(t, results, len(many))
		assert.Equal(t, many[4999], results[4999].Example)
	})

	t.Run("runs are listed newest first", func(t *testing.T) {
		newSet(t, "runs")
		first, second := newRun(t, "runs"), newRun(t, "runs")

		got, err := repo.ListRuns("runs")

		require.NoError(t, err)
		assert.Equal(t, []*testset.Run{second, first}, got)
		other := *first
		other.ID, other.TestSetID = uuid.V7(), "no-set"
		assert.ErrorIs(t, repo.CreateRun(&other, examples), testset.ErrNotFound)
	})

	t.Run("a result is stored once, with its scores", func(t *testing.T) {
		newSet(t, "results")
		run := newRun(t, "results")
		cost := int64(1500)
		passed := testset.Result{
			Position: 1, Example: examples[1], Status: testset.ResultFailed, PromptTokens: 10, CompletionTokens: 3,
			CostNanoUSD: &cost, Duration: 1200 * time.Millisecond, DetailHash: hash("d"),
			Scores: []testset.Score{
				{Check: "amount", Passed: true},
				{Check: "topic", Expected: []string{"a", "ção"}, Actual: []string{"a", "b"}},
			},
		}
		failed := testset.Result{Position: 2, Example: examples[2], Status: testset.ResultError, Error: "não deu", DetailHash: hash("d")}
		for _, r := range []testset.Result{passed, failed} {
			saved, err := repo.SaveResult(run.ID, &r)
			require.NoError(t, err)
			assert.True(t, saved)
		}
		again := passed
		again.Status = testset.ResultPassed
		saved, err := repo.SaveResult(run.ID, &again)
		require.NoError(t, err)
		assert.False(t, saved)

		got, err := repo.ListResults(run.ID)

		require.NoError(t, err)
		assert.Equal(t, []*testset.Result{{Position: 0, Example: examples[0], Status: testset.ResultPending}, &passed, &failed}, got)
	})

	t.Run("one owner at a time", func(t *testing.T) {
		newSet(t, "owners")
		run := newRun(t, "owners")
		claim := func(owner string, at time.Time) bool {
			ok, err := repo.ClaimRun(run.ID, owner, at, at.Add(-time.Minute))
			require.NoError(t, err)
			return ok
		}
		unowned := func(at time.Time) bool {
			ids, err := repo.UnownedRuns(at.Add(-time.Minute))
			require.NoError(t, err)
			for _, id := range ids {
				if id == run.ID {
					return true
				}
			}
			return false
		}

		assert.True(t, unowned(now))
		assert.True(t, claim("one", now))
		assert.False(t, unowned(now))
		assert.False(t, claim("two", now.Add(30*time.Second)))
		mine, err := repo.Heartbeat(run.ID, "one", now.Add(50*time.Second))
		require.NoError(t, err)
		assert.True(t, mine)
		assert.False(t, claim("two", now.Add(100*time.Second)), "the heartbeat keeps the run")
		assert.True(t, unowned(now.Add(111*time.Second)))
		assert.True(t, claim("two", now.Add(111*time.Second)), "the owner is gone")
		mine, err = repo.Heartbeat(run.ID, "one", now.Add(112*time.Second))
		require.NoError(t, err)
		assert.False(t, mine)
		ended, err := repo.FinishRun(run.ID, "one", testset.RunFinished, "", now)
		require.NoError(t, err)
		assert.False(t, ended, "only the owner ends a run")

		require.NoError(t, repo.ReleaseRun(run.ID, "one")) // not the owner, so nothing happens
		assert.False(t, claim("three", now.Add(112*time.Second)))
		require.NoError(t, repo.ReleaseRun(run.ID, "two"))
		assert.True(t, claim("three", now.Add(112*time.Second)))

		ended, err = repo.FinishRun(run.ID, "three", testset.RunFailed, "no money", now)
		require.NoError(t, err)
		assert.True(t, ended)
		got, err := repo.FindRun(run.ID)
		require.NoError(t, err)
		assert.Equal(t, testset.RunFailed, got.Status)
		assert.Equal(t, "no money", got.Error)
		assert.Equal(t, now, *got.FinishedAt)
		assert.False(t, claim("four", now.Add(time.Hour)), "an ended run stays ended")
		assert.False(t, unowned(now.Add(time.Hour)))
	})

	t.Run("cancel takes the run from its owner", func(t *testing.T) {
		newSet(t, "cancel")
		run := newRun(t, "cancel")
		_, err := repo.ClaimRun(run.ID, "one", now, now)
		require.NoError(t, err)

		cancelled, err := repo.CancelRun(run.ID, now)
		require.NoError(t, err)
		assert.True(t, cancelled)
		cancelled, err = repo.CancelRun(run.ID, now)
		require.NoError(t, err)
		assert.False(t, cancelled)
		mine, err := repo.Heartbeat(run.ID, "one", now)
		require.NoError(t, err)
		assert.False(t, mine)
	})
}
