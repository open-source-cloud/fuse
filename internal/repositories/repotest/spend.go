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

// SpendReports checks the reports of an empty SpendRepository. newRun stores a run of a schema that
// keeps the given metadata and returns its id.
func SpendReports(t *testing.T, repo repositories.SpendRepository, newRun func(t *testing.T, metadata map[string]string) string) {
	t.Helper()
	day := func(d int) time.Time { return time.Date(2026, 11, d, 23, 0, 0, 0, time.UTC) }
	acme, zeta := newRun(t, map[string]string{"client": "acme", "product": "billing"}), newRun(t, map[string]string{"client": "zeta", "product": "billing"})
	plain := newRun(t, nil)
	for _, c := range []spend.Charge{
		{WorkflowID: acme, SchemaID: "one", At: day(1), Cost: 100},
		{WorkflowID: acme, SchemaID: "one", At: day(2), Cost: 20},
		{WorkflowID: acme, SchemaID: "one", At: day(2), Unpriced: true},
		{WorkflowID: zeta, SchemaID: "two", At: day(2), Cost: 3000},
		{WorkflowID: plain, SchemaID: "two", At: day(3), Cost: 7},
		{SchemaID: "two", At: day(3), Cost: 1}, // a run that is not stored
		{WorkflowID: acme, SchemaID: "one", At: day(4), Cost: 50000},
	} {
		require.NoError(t, repo.Add(c))
	}
	group := func(key string, cost spend.USD, unpriced int64) spend.Group {
		return spend.Group{Key: key, Amount: spend.Amount{Cost: cost, Unpriced: unpriced}}
	}
	tests := []struct {
		name string
		q    spend.ReportQuery
		want spend.Report
	}{
		{name: "by schema", q: spend.ReportQuery{GroupBy: spend.BySchema}, want: spend.Report{
			Total: spend.Amount{Cost: 3128, Unpriced: 1}, Groups: []spend.Group{group("two", 3008, 0), group("one", 120, 1)},
		}},
		{name: "by day", q: spend.ReportQuery{GroupBy: spend.ByDay}, want: spend.Report{
			Total:  spend.Amount{Cost: 3128, Unpriced: 1},
			Groups: []spend.Group{group("2026-11-01", 100, 0), group("2026-11-02", 3020, 1), group("2026-11-03", 8, 0)},
		}},
		{name: "by a value, with the rest only in the total", q: spend.ReportQuery{GroupBy: spend.ByMetadata, GroupName: "client"}, want: spend.Report{
			Total: spend.Amount{Cost: 3128, Unpriced: 1}, Groups: []spend.Group{group("zeta", 3000, 0), group("acme", 120, 1)},
		}},
		{name: "one schema", q: spend.ReportQuery{GroupBy: spend.ByMetadata, GroupName: "client", SchemaID: "one"}, want: spend.Report{
			Total: spend.Amount{Cost: 120, Unpriced: 1}, Groups: []spend.Group{group("acme", 120, 1)},
		}},
		{name: "the days of one value", q: spend.ReportQuery{GroupBy: spend.ByDay, MetadataName: "client", MetadataValue: "acme"}, want: spend.Report{
			Total: spend.Amount{Cost: 120, Unpriced: 1}, Groups: []spend.Group{group("2026-11-01", 100, 0), group("2026-11-02", 20, 1)},
		}},
		{name: "cut at the limit", q: spend.ReportQuery{GroupBy: spend.BySchema, Limit: 1}, want: spend.Report{
			Total: spend.Amount{Cost: 3128, Unpriced: 1}, Groups: []spend.Group{group("two", 3008, 0)}, More: true,
		}},
		{name: "nothing spent", q: spend.ReportQuery{GroupBy: spend.BySchema, SchemaID: "none"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := tt.q
			q.From, q.Until = spend.Day(day(1)), spend.Day(day(4))
			if q.Limit == 0 {
				q.Limit = 10
			}

			got, err := repo.Report(q)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("of one run", func(t *testing.T) {
		got, err := repo.RunSpend(acme)
		require.NoError(t, err)
		assert.Equal(t, spend.Amount{Cost: 50120, Unpriced: 1}, got)

		got, err = repo.RunSpend(workflow.NewID().String())
		require.NoError(t, err)
		assert.Zero(t, got)
	})
}
