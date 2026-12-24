package spend

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/open-source-cloud/fuse/internal/llm"
)

const (
	anyModel      = "*"
	tokensPerUnit = 1_000_000
)

// Price is what a model costs in US dollars per million tokens.
type Price struct {
	Prompt     float64
	Completion float64
}

func (p Price) free() bool { return p == Price{} }

// cost prices the tokens of a call. Cached prompt tokens count at the full price.
func (p Price) cost(u llm.Usage) USD {
	return FromFloat((float64(u.PromptTokens)*p.Prompt + float64(u.CompletionTokens)*p.Completion) / tokensPerUnit)
}

// Prices maps "provider/model", or "provider/*" for the other models of a provider, to a price.
type Prices map[string]Price

// ParsePrices reads entries such as "openai/gpt-4o=2.50:10". Ollama is free unless an entry says
// otherwise, because it runs on the operator's own machine.
func ParsePrices(entries []string) (Prices, error) {
	prices := Prices{llm.ProviderOllama + "/" + anyModel: {}}
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, value, _ := strings.Cut(entry, "=")
		name = strings.TrimSpace(name)
		prompt, completion, _ := strings.Cut(value, ":")
		in, inErr := parseAmount(prompt)
		out, outErr := parseAmount(completion)
		provider, model, _ := strings.Cut(name, "/")
		if provider == "" || model == "" || inErr != nil || outErr != nil {
			return nil, fmt.Errorf("price %q must look like provider/model=prompt:completion, in US dollars per million tokens", entry)
		}
		prices[name] = Price{Prompt: in, Completion: out}
	}
	return prices, nil
}

func parseAmount(s string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, err
	}
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid amount %q", s)
	}
	return v, nil
}

// find returns the price of a model, if it is known.
func (p Prices) find(provider, model string) (Price, bool) {
	if price, ok := p[provider+"/"+model]; ok {
		return price, true
	}
	price, ok := p[provider+"/"+anyModel]
	return price, ok
}
