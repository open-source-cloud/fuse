package spend_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// backend is a fake API that returns the same body to every request.
type backend struct {
	url   string
	calls atomic.Int32
}

func newBackend(t *testing.T, body string) *backend {
	t.Helper()
	b := &backend{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		b.calls.Add(1)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	b.url = server.URL
	return b
}

const answer = `{"id":"1","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],"usage":`

const (
	tokensOnly = answer + `{"prompt_tokens":1000,"completion_tokens":100,"total_tokens":1100}}`
	withCost   = answer + `{"prompt_tokens":1000,"completion_tokens":100,"total_tokens":1100,"cost":0.4}}`
	ownKey     = answer + `{"prompt_tokens":1000,"completion_tokens":100,"total_tokens":1100,"cost":0.01,"is_byok":true,"cost_details":{"upstream_inference_cost":0.2}}}`
	noUsage    = answer + `null}`
	badArgs    = `{"id":"1","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{oops"}}]}}],"usage":{"prompt_tokens":1000,"completion_tokens":100,"total_tokens":1100}}`
	decision   = `{"answers":{"q":{"type":"noul","noul":0.9}},"usage":{"input_tokens":10,"output_tokens":1,"cost":0.4}}`
)

type engineLimits struct{ run, day, month float64 }

func guarded(t *testing.T, store spend.Store, name string, b *backend, limits engineLimits, prices ...string) llm.Provider {
	t.Helper()
	parsed, err := spend.ParsePrices(prices)
	require.NoError(t, err)
	guard, err := spend.NewGuard(store, limits.run, limits.day, limits.month, parsed)
	require.NoError(t, err)
	inner := llm.NewStaticRegistry(map[string]llm.Provider{name: llm.NewProvider(llm.Config{Name: name, APIKey: "k", BaseURL: b.url, Model: "m"})}, name)
	p, err := spend.NewRegistry(inner, guard).Get(context.Background(), "", name)
	require.NoError(t, err)
	return p
}

func inRun(id, schema string, limit *workflow.SpendLimitConfig) context.Context {
	return spend.WithRun(context.Background(), spend.Run{WorkflowID: id, SchemaID: schema, Limits: spend.LimitsFrom(limit)})
}

// ask opens the model and runs one turn.
func ask(ctx context.Context, p llm.Provider) error {
	m, err := p.Model(ctx, "")
	if err != nil {
		return err
	}
	req := &model.LLMRequest{Model: m.Name(), Contents: []*genai.Content{genai.NewContentFromText("hi", genai.RoleUser)}}
	for _, err := range m.GenerateContent(ctx, req, false) {
		if err != nil {
			return err
		}
	}
	return nil
}

func spentBy(t *testing.T, store spend.Store, run string) spend.USD {
	t.Helper()
	totals, err := store.Totals(run, "s", time.Now())
	require.NoError(t, err)
	return totals.Run
}

func dollars(v float64) *float64 { return &v }

func TestLimitStopsTheNextCall(t *testing.T) {
	tests := map[string]struct {
		engine   engineLimits
		schema   *workflow.SpendLimitConfig
		otherRun string // schema of a second run; empty stays in the same run
		stops    bool
	}{
		"workflow run":                    {schema: &workflow.SpendLimitConfig{RunUSD: dollars(0.7)}, stops: true},
		"workflow run, another run":       {schema: &workflow.SpendLimitConfig{RunUSD: dollars(0.7)}, otherRun: "s"},
		"workflow day":                    {schema: &workflow.SpendLimitConfig{DayUSD: dollars(0.7)}, otherRun: "s", stops: true},
		"workflow month":                  {schema: &workflow.SpendLimitConfig{MonthUSD: dollars(0.7)}, otherRun: "s", stops: true},
		"workflow month, other workflow":  {schema: &workflow.SpendLimitConfig{MonthUSD: dollars(0.7)}, otherRun: "t"},
		"engine run":                      {engine: engineLimits{run: 0.7}, stops: true},
		"engine day, other workflow":      {engine: engineLimits{day: 0.7}, otherRun: "t", stops: true},
		"engine month, other workflow":    {engine: engineLimits{month: 0.7}, otherRun: "t", stops: true},
		"engine limit with a looser flow": {engine: engineLimits{run: 0.7}, schema: &workflow.SpendLimitConfig{RunUSD: dollars(50)}, stops: true},
		"limit equal to what was spent":   {engine: engineLimits{run: 0.8}, stops: true},
		"below the limit":                 {engine: engineLimits{run: 0.81}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			b, store := newBackend(t, withCost), repositories.NewMemorySpendRepository()
			p := guarded(t, store, llm.ProviderOpenRouter, b, tt.engine)
			first := inRun("w1", "s", tt.schema)
			require.NoError(t, ask(first, p))
			require.NoError(t, ask(first, p), "0.40 is below the limit, so the second call may pass it")
			next := first
			if tt.otherRun != "" {
				next = inRun("w2", tt.otherRun, tt.schema)
			}

			err := ask(next, p)

			if !tt.stops {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, spend.ErrLimitReached)
			assert.Contains(t, err.Error(), "US$ 0.8 of US$ 0.")
			assert.EqualValues(t, 2, b.calls.Load(), "the refused call must not reach the provider")
		})
	}
}

func TestCallCost(t *testing.T) {
	tests := map[string]struct {
		provider, body string
		prices         []string
		want           spend.USD
		wantErr        error
	}{
		"reported by OpenRouter":          {provider: llm.ProviderOpenRouter, body: withCost, want: 400_000_000},
		"reported cost beats the price":   {provider: llm.ProviderOpenRouter, body: withCost, prices: []string{"openrouter/m=1:1"}, want: 400_000_000},
		"own key adds the provider's":     {provider: llm.ProviderOpenRouter, body: ownKey, want: 210_000_000},
		"OpenRouter without a cost":       {provider: llm.ProviderOpenRouter, body: tokensOnly, wantErr: spend.ErrUnknownCost},
		"priced by tokens":                {provider: llm.ProviderOpenAI, body: tokensOnly, prices: []string{"openai/m=2.50:10"}, want: 3_500_000},
		"priced by the provider's price":  {provider: llm.ProviderOpenAI, body: tokensOnly, prices: []string{"openai/*=1:0"}, want: 1_000_000},
		"priced but no usage":             {provider: llm.ProviderOpenAI, body: noUsage, prices: []string{"openai/m=1:1"}, wantErr: spend.ErrUnknownCost},
		"an answer that cannot be parsed": {provider: llm.ProviderOpenAI, body: badArgs, prices: []string{"openai/m=2.50:10"}, want: 3_500_000, wantErr: errAny},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			store := repositories.NewMemorySpendRepository()
			p := guarded(t, store, tt.provider, newBackend(t, tt.body), engineLimits{run: 5}, tt.prices...)

			err := ask(inRun("w", "s", nil), p)

			switch {
			case tt.wantErr == nil:
				require.NoError(t, err)
			case errors.Is(tt.wantErr, errAny):
				require.Error(t, err)
			default:
				require.ErrorIs(t, err, tt.wantErr)
			}
			assert.Equal(t, tt.want, spentBy(t, store, "w"))
		})
	}
}

var errAny = errors.New("any error")

func TestUnknownPriceRefusesTheCall(t *testing.T) {
	b := newBackend(t, tokensOnly)
	p := guarded(t, repositories.NewMemorySpendRepository(), llm.ProviderOpenAI, b, engineLimits{month: 5}, "openai/other=1:1")

	err := ask(inRun("w", "s", nil), p)

	require.ErrorIs(t, err, spend.ErrUnknownPrice)
	assert.Contains(t, err.Error(), "openai/m")
	assert.Zero(t, b.calls.Load())
}

func TestFreeModelsWorkAfterTheLimit(t *testing.T) {
	store := repositories.NewMemorySpendRepository()
	require.NoError(t, store.Add(spend.Charge{WorkflowID: "w", SchemaID: "s", At: time.Now(), Cost: spend.FromFloat(9)}))
	p := guarded(t, store, llm.ProviderOllama, newBackend(t, tokensOnly), engineLimits{run: 5})

	require.NoError(t, ask(inRun("w", "s", nil), p))
}

func TestWithoutALimitCallsAreOnlyRecorded(t *testing.T) {
	tests := map[string]struct {
		provider, body string
		prices         []string
		want           spend.Amount
	}{
		"reported cost":     {provider: llm.ProviderOpenRouter, body: withCost, want: spend.Amount{Cost: 400_000_000}},
		"known price":       {provider: llm.ProviderOpenAI, body: tokensOnly, prices: []string{"openai/m=2.50:10"}, want: spend.Amount{Cost: 3_500_000}},
		"unknown price":     {provider: llm.ProviderOpenAI, body: tokensOnly, want: spend.Amount{Unpriced: 1}},
		"no reported usage": {provider: llm.ProviderOpenRouter, body: noUsage, want: spend.Amount{Unpriced: 1}},
		"free model":        {provider: llm.ProviderOllama, body: tokensOnly},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			store := repositories.NewMemorySpendRepository()

			require.NoError(t, ask(inRun("w", "s", nil), guarded(t, store, tt.provider, newBackend(t, tt.body), engineLimits{}, tt.prices...)))

			got, err := store.RunSpend("w")
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestWithoutALimitNothingFails(t *testing.T) {
	b := newBackend(t, tokensOnly)
	p := guarded(t, failingStore{}, llm.ProviderOpenAI, b, engineLimits{}, "openai/m=1:1")

	require.NoError(t, ask(inRun("w", "s", nil), p), "the record cannot be written")
	require.NoError(t, ask(context.Background(), p), "a call outside of a run")
	assert.EqualValues(t, 2, b.calls.Load())
}

func TestCallOutsideARunIsRefusedWithAnEngineLimit(t *testing.T) {
	b := newBackend(t, withCost)

	err := ask(context.Background(), guarded(t, repositories.NewMemorySpendRepository(), llm.ProviderOpenRouter, b, engineLimits{run: 1}))

	require.Error(t, err)
	assert.Zero(t, b.calls.Load())
}

func TestStoreFailures(t *testing.T) {
	t.Run("a total that cannot be read refuses the call", func(t *testing.T) {
		b := newBackend(t, withCost)

		err := ask(inRun("w", "s", nil), guarded(t, failingStore{}, llm.ProviderOpenRouter, b, engineLimits{run: 1}))

		require.ErrorIs(t, err, errStore)
		assert.Zero(t, b.calls.Load())
	})
	t.Run("a charge that cannot be written fails the node", func(t *testing.T) {
		b := newBackend(t, withCost)

		err := ask(inRun("w", "s", nil), guarded(t, failingStore{readable: true}, llm.ProviderOpenRouter, b, engineLimits{run: 1}))

		require.ErrorIs(t, err, errStore)
	})
}

func TestDecisionModelsAreLimited(t *testing.T) {
	b, store := newBackend(t, decision), repositories.NewMemorySpendRepository()
	p, ok := guarded(t, store, llm.ProviderOpenRouter, b, engineLimits{run: 0.4}).(llm.Decider)
	require.True(t, ok)
	ctx, req := inRun("w", "s", nil), llm.DecisionRequest{Model: "jev"}
	got, err := p.Decide(ctx, req)
	require.NoError(t, err)
	assert.InDelta(t, 0.9, *got.Answers["q"].Yes, 0.001)

	_, err = p.Decide(ctx, req)

	require.ErrorIs(t, err, spend.ErrLimitReached)
	assert.EqualValues(t, 1, b.calls.Load())
}

func TestProvidersWithoutDecisionsStayWithout(t *testing.T) {
	p := guarded(t, failingStore{}, llm.ProviderOpenAI, newBackend(t, tokensOnly), engineLimits{})

	_, ok := p.(llm.Decider)

	assert.False(t, ok)
}

func TestParsePrices(t *testing.T) {
	for _, bad := range []string{"openai/gpt-4o", "openai/gpt-4o=1", "gpt-4o=1:2", "openai/=1:2", "openai/m=-1:2", "openai/m=NaN:2", "openai/m=1:Inf", "openai/m=1:2:3"} {
		t.Run(bad, func(t *testing.T) {
			_, err := spend.ParsePrices([]string{bad})
			assert.Error(t, err)
		})
	}
	got, err := spend.ParsePrices([]string{" ollama/llama3.1:8b = 1 : 2 ", ""})
	require.NoError(t, err)
	assert.Equal(t, spend.Price{Prompt: 1, Completion: 2}, got["ollama/llama3.1:8b"])
}

func TestFromFloatRoundsUp(t *testing.T) {
	assert.EqualValues(t, 5733, spend.FromFloat(0.000005733))
	assert.EqualValues(t, 1, spend.FromFloat(1e-12))
	assert.EqualValues(t, 0, spend.FromFloat(0))
	assert.Positive(t, spend.FromFloat(1e30))
}

var errStore = errors.New("database is down")

// failingStore cannot write, nor read unless readable.
type failingStore struct{ readable bool }

func (failingStore) Add(spend.Charge) error { return errStore }

func (s failingStore) Totals(string, string, time.Time) (spend.Totals, error) {
	if s.readable {
		return spend.Totals{}, nil
	}
	return spend.Totals{}, errStore
}

func TestTestRunHasItsOwnTotal(t *testing.T) {
	limit := spend.LimitsFrom(&workflow.SpendLimitConfig{RunUSD: dollars(0.4)})
	first := spend.WithRun(context.Background(), spend.NewTestRun("s", limit))
	second := spend.WithRun(context.Background(), spend.NewTestRun("s", limit))
	store := repositories.NewMemorySpendRepository()
	p := guarded(t, store, llm.ProviderOpenRouter, newBackend(t, withCost), engineLimits{})

	require.NoError(t, ask(first, p))
	require.ErrorIs(t, ask(first, p), spend.ErrLimitReached)
	require.NoError(t, ask(second, p), "another example starts from zero")

	totals, err := store.Totals("", "s", time.Now())
	require.NoError(t, err)
	assert.Zero(t, totals.Run)
	assert.Equal(t, spend.FromFloat(0.8), totals.SchemaDay)
}
