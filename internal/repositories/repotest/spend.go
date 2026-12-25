package repotest

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Spend checks an empty SpendRepository. newWorkflow stores a workflow and returns its id.
func Spend(t *testing.T, repo repositories.SpendRepository, newWorkflow func(t *testing.T) workflow.ID) {
	t.Helper()
	add := func(t *testing.T, wf, schema string, at time.Time, cost spend.USD) {
		t.Helper()
		require.NoError(t, repo.Add(spend.Charge{WorkflowID: wf, SchemaID: schema, At: at, Cost: cost}))
	}

	t.Run("totals by run, schema, day and month", func(t *testing.T) {
		a, b := newWorkflow(t).String(), newWorkflow(t).String()
		now := time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC)
		add(t, a, "one", now, 1)
		add(t, a, "one", now.AddDate(0, 0, -30), 10) // first day of the month
		add(t, a, "one", now.AddDate(0, 0, -31), 100)
		add(t, a, "one", now.Add(time.Hour), 1000) // next month
		add(t, b, "two", now, 10000)
		add(t, b, "two", now.AddDate(0, 0, -1), 100000)

		// 20:30 in Sao Paulo is the same instant, so it is the same UTC day.
		got, err := repo.Totals(a, "one", now.In(time.FixedZone("-03", -3*60*60)))

		require.NoError(t, err)
		assert.Equal(t, spend.Totals{Run: 1111, SchemaDay: 1, SchemaMonth: 11, Day: 10001, Month: 110011}, got)
	})

	t.Run("a run that is not stored counts in the day and month", func(t *testing.T) {
		at := time.Date(2024, 3, 5, 12, 0, 0, 0, time.UTC)
		add(t, "", "tested", at, 7)

		got, err := repo.Totals("", "tested", at)

		require.NoError(t, err)
		assert.Equal(t, spend.Totals{SchemaDay: 7, SchemaMonth: 7, Day: 7, Month: 7}, got)
	})

	t.Run("nothing spent", func(t *testing.T) {
		got, err := repo.Totals(workflow.NewID().String(), "none", time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))

		require.NoError(t, err)
		assert.Equal(t, spend.Totals{}, got)
	})

	t.Run("concurrent charges add up", func(t *testing.T) {
		wf, now := newWorkflow(t).String(), time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				assert.NoError(t, repo.Add(spend.Charge{WorkflowID: wf, SchemaID: "busy", At: now, Cost: 3}))
			})
		}
		wg.Wait()

		got, err := repo.Totals(wf, "busy", now)

		require.NoError(t, err)
		assert.Equal(t, spend.Totals{Run: 60, SchemaDay: 60, SchemaMonth: 60, Day: 60, Month: 60}, got)
	})
}
