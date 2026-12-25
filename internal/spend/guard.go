package spend

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/llm"
)

var (
	// ErrLimitReached is returned instead of calling a model once a limit is used up.
	ErrLimitReached = errors.New("AI spending limit reached")
	// ErrUnknownPrice is returned instead of calling a model whose cost could not be counted.
	ErrUnknownPrice = errors.New("a spending limit is set, but the price of the model is unknown")
	// ErrUnknownCost is returned when a backend answered without saying what the call used.
	ErrUnknownCost = errors.New("a spending limit is set, but the provider did not report what the call used")
	errNoRun       = errors.New("a spending limit is set, but the model call belongs to no workflow run")
)

// Guard decides whether a model may be called and records what each call cost.
type Guard struct {
	store  Store
	limits Limits
	prices Prices
	now    func() time.Time
}

// NewGuard returns a guard with limits for the whole engine. Workflows add their own.
func NewGuard(store Store, runUSD, dayUSD, monthUSD float64, prices Prices) (*Guard, error) {
	for _, v := range []float64{runUSD, dayUSD, monthUSD} {
		if v < 0 || math.IsNaN(v) {
			return nil, fmt.Errorf("a spending limit cannot be %v", v)
		}
	}
	limits := Limits{Run: FromFloat(runUSD), Day: FromFloat(dayUSD), Month: FromFloat(monthUSD)}
	return &Guard{store: store, limits: limits, prices: prices, now: time.Now}, nil
}

// meter returns the meter of the run in ctx for one model, or nil when there is nothing to count: no
// limit applies, or the model is free.
func (g *Guard) meter(ctx context.Context, provider, model string) (*meter, error) {
	run, known := ctx.Value(runKey{}).(Run)
	if g.limits.none() && run.Limits.none() {
		return nil, nil
	}
	if !known {
		return nil, errNoRun
	}
	price, priced := g.prices.find(provider, model)
	if priced && price.free() {
		return nil, nil
	}
	// OpenRouter returns the cost of each call, so it needs no price.
	if !priced && provider != llm.ProviderOpenRouter {
		return nil, fmt.Errorf("%w: add %s/%s to LLM_PRICES", ErrUnknownPrice, provider, model)
	}
	return &meter{guard: g, run: run, price: price, priced: priced, name: provider + "/" + model}, nil
}

// meter counts the calls one run makes to one model.
type meter struct {
	guard  *Guard
	run    Run
	price  Price
	priced bool
	name   string
}

// allow returns an error when a limit is used up. A call that was allowed is not stopped, so calls
// already in progress can pass the limit by what they cost.
func (m *meter) allow() error {
	spent, err := m.guard.store.Totals(m.run.WorkflowID, m.run.SchemaID, m.guard.now())
	if err != nil {
		return fmt.Errorf("read what AI nodes spent: %w", err)
	}
	if m.run.tested != nil {
		spent.Run = USD(m.run.tested.Load())
	}
	engine, schema := m.guard.limits, m.run.Limits
	for _, check := range []struct {
		scope        string
		spent, limit USD
	}{
		{"this run (workflow limit)", spent.Run, schema.Run},
		{"this run (engine limit)", spent.Run, engine.Run},
		{"this workflow today", spent.SchemaDay, schema.Day},
		{"this workflow this month", spent.SchemaMonth, schema.Month},
		{"all workflows today", spent.Day, engine.Day},
		{"all workflows this month", spent.Month, engine.Month},
	} {
		if check.limit > 0 && check.spent >= check.limit {
			return fmt.Errorf("%w: %s spent %s of %s", ErrLimitReached, check.scope, check.spent, check.limit)
		}
	}
	return nil
}

// charge records a call. bill is what the HTTP response said and usage what the model reported. failed
// tells that the call has no answer, and then missing usage is not an error.
func (m *meter) charge(bill llm.Bill, usage llm.Usage, failed bool) error {
	if bill.Usage != (llm.Usage{}) {
		usage = bill.Usage
	}
	var cost USD
	switch {
	case bill.CostReported:
		cost = FromFloat(bill.CostUSD)
	case m.priced && usage != (llm.Usage{}):
		cost = m.price.cost(usage)
	case failed:
		return nil
	default:
		return fmt.Errorf("%w: %s", ErrUnknownCost, m.name)
	}
	if cost <= 0 {
		return nil
	}
	if m.run.tested != nil {
		m.run.tested.Add(int64(cost))
	}
	err := m.guard.store.Add(Charge{WorkflowID: m.run.WorkflowID, SchemaID: m.run.SchemaID, At: m.guard.now(), Cost: cost})
	if err != nil {
		log.Error().Err(err).Str("workflow", m.run.WorkflowID).Str("model", m.name).Stringer("cost", cost).Msg("could not record what an ai call cost")
		return fmt.Errorf("record what the AI call cost: %w", err)
	}
	return nil
}
