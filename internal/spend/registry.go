package spend

import (
	"context"
	"errors"
	"iter"

	"google.golang.org/adk/v2/model"

	"github.com/open-source-cloud/fuse/internal/llm"
)

// registry hands out providers whose calls are checked and charged.
type registry struct {
	llm.Registry
	guard *Guard
}

// NewRegistry wraps the providers of inner with the guard.
func NewRegistry(inner llm.Registry, guard *Guard) llm.Registry {
	return registry{Registry: inner, guard: guard}
}

// Get returns the guarded provider registered under name.
func (r registry) Get(ctx context.Context, environment, name string) (llm.Provider, error) {
	return r.wrap(r.Registry.Get(ctx, environment, name))
}

// Default returns the guarded default provider.
func (r registry) Default(ctx context.Context, environment string) (llm.Provider, error) {
	return r.wrap(r.Registry.Default(ctx, environment))
}

func (r registry) wrap(p llm.Provider, err error) (llm.Provider, error) {
	if err != nil {
		return nil, err
	}
	guarded := provider{Provider: p, guard: r.guard}
	if d, ok := p.(llm.Decider); ok {
		return decider{provider: guarded, inner: d}, nil
	}
	return guarded, nil
}

type provider struct {
	llm.Provider
	guard *Guard
}

// Model returns the model, metered when it can cost something to the run in ctx.
func (p provider) Model(ctx context.Context, name string) (model.LLM, error) {
	m, err := p.Provider.Model(ctx, name)
	if err != nil {
		return nil, err
	}
	meter, err := p.guard.meter(ctx, p.Name(), m.Name())
	if err != nil {
		return nil, err
	}
	if meter == nil {
		return m, nil
	}
	return guardedModel{LLM: m, meter: meter}, nil
}

// decider is a provider that also has decision models.
type decider struct {
	provider
	inner llm.Decider
}

// Decide asks a decision model, metered and within the limits of the run in ctx.
func (d decider) Decide(ctx context.Context, req llm.DecisionRequest) (llm.Decision, error) {
	meter, err := d.guard.meter(ctx, d.Name(), req.Model)
	if err != nil {
		return llm.Decision{}, err
	}
	if meter == nil {
		return d.inner.Decide(ctx, req)
	}
	if err := meter.allow(); err != nil {
		return llm.Decision{}, err
	}
	ctx, receipt := llm.WithReceipt(ctx)
	decision, err := d.inner.Decide(ctx, req)
	return decision, errors.Join(err, meter.charge(receipt.Take(), decision.Usage, err != nil))
}

type guardedModel struct {
	model.LLM
	meter *meter
}

// GenerateContent runs one model turn. The turn is charged before its answer is passed on, because the
// caller may stop reading there.
func (m guardedModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if err := m.meter.allow(); err != nil {
			yield(nil, err)
			return
		}
		ctx, receipt := llm.WithReceipt(ctx)
		for resp, err := range m.LLM.GenerateContent(ctx, req, stream) {
			if err != nil {
				yield(nil, errors.Join(err, m.meter.charge(receipt.Take(), llm.Usage{}, true)))
				return
			}
			if !resp.Partial {
				if err := m.meter.charge(receipt.Take(), llm.UsageFrom(resp.UsageMetadata), false); err != nil {
					yield(nil, err)
					return
				}
			}
			if !yield(resp, nil) {
				return
			}
		}
	}
}
