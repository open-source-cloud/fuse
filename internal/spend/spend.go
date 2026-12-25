// Package spend records what AI nodes spend (ADR-0100) and stops them at a limit (ADR-0058). It wraps the LLM providers, so every
// model call of every node passes through it, whichever function makes the call.
package spend

import (
	"context"
	"math"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// USD is an amount in billionths of a US dollar. One token can cost as little as a few of them.
type USD int64

const oneUSD USD = 1_000_000_000

// FromFloat converts dollars, rounding up so that a cost or a limit above zero never becomes zero.
func FromFloat(dollars float64) USD {
	const maxDollars = float64(math.MaxInt64 / int64(oneUSD))
	// Rounding to a millionth of the unit first hides the error of the binary fraction.
	units := math.Round(min(dollars, maxDollars)*float64(oneUSD)*1e6) / 1e6
	return USD(math.Ceil(units))
}

// Float returns the amount in dollars.
func (a USD) Float() float64 { return float64(a) / float64(oneUSD) }

// String formats the amount, such as "US$ 0.0125".
func (a USD) String() string {
	return "US$ " + strconv.FormatFloat(a.Float(), 'f', -1, 64)
}

// Limits are the most that may be spent per run, day and month. Zero is no limit.
type Limits struct {
	Run, Day, Month USD
}

// LimitsFrom reads the limits of a workflow, which may be nil.
func LimitsFrom(c *workflow.SpendLimitConfig) Limits {
	if c == nil {
		return Limits{}
	}
	amount := func(v *float64) USD {
		if v == nil {
			return 0
		}
		return FromFloat(*v)
	}
	return Limits{Run: amount(c.RunUSD), Day: amount(c.DayUSD), Month: amount(c.MonthUSD)}
}

func (l Limits) none() bool { return l == Limits{} }

// Run is the workflow run that spends.
type Run struct {
	WorkflowID string
	SchemaID   string
	// Limits are the limits of the workflow's schema.
	Limits Limits
	// tested is set for a run that is not stored, and keeps what it spent.
	tested *atomic.Int64
}

// NewTestRun returns a run that is not a stored execution, such as one example of a test set. It has
// its own total for the limits per run, and counts in the day and month of its schema like any other.
func NewTestRun(schemaID string, limits Limits) Run {
	return Run{SchemaID: schemaID, Limits: limits, tested: &atomic.Int64{}}
}

type runKey struct{}

// WithRun returns a context whose model calls are charged to run.
func WithRun(ctx context.Context, run Run) context.Context {
	return context.WithValue(ctx, runKey{}, run)
}

// Charge is the cost of one model call.
type Charge struct {
	// WorkflowID is empty for a run that is not stored. Its cost only counts in the day and month.
	WorkflowID string
	SchemaID   string
	At         time.Time
	Cost       USD
	// Unpriced tells that the call was made and its cost is unknown.
	Unpriced bool
}

// Totals is what was spent so far, seen from one run.
type Totals struct {
	Run         USD // by the run
	SchemaDay   USD // by all runs of its schema today
	SchemaMonth USD // by all runs of its schema this month
	Day         USD // by every workflow today
	Month       USD // by every workflow this month
}

// Store keeps what was spent. Days and months are in UTC.
type Store interface {
	// Add records a charge. Concurrent charges add up.
	Add(c Charge) error
	// Totals returns what was spent in the day and month of at.
	Totals(workflowID, schemaID string, at time.Time) (Totals, error)
}

// Day returns the start of the UTC day of t.
func Day(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// Month returns the first day of the UTC month of t and of the month after it.
func Month(t time.Time) (first, next time.Time) {
	y, m, _ := t.UTC().Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, time.UTC), time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
}
