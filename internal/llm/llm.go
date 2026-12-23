// Package llm builds the model connections Fuse nodes use. The model interface, its request and
// response types and the clients of each backend come from adk-go (ADR-0043); this package only adds
// what is specific to Fuse: named providers, built per workflow environment.
package llm

import (
	"context"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// Provider is a named, configured connection to a model backend.
type Provider interface {
	// Name returns the provider's registry key (e.g. "openai", "ollama").
	Name() string
	// Model returns the model called name, or the provider's default model when name is empty.
	Model(ctx context.Context, name string) (model.LLM, error)
}

// Usage reports the tokens one or more completions used.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
}

// Add adds the tokens of o to u.
func (u *Usage) Add(o Usage) {
	u.PromptTokens += o.PromptTokens
	u.CompletionTokens += o.CompletionTokens
	u.TotalTokens += o.TotalTokens
}

// UsageFrom reads the usage of a model response. Reasoning tokens count as completion tokens,
// because providers bill them as such.
func UsageFrom(m *genai.GenerateContentResponseUsageMetadata) Usage {
	if m == nil {
		return Usage{}
	}
	return Usage{
		PromptTokens:     int(m.PromptTokenCount),
		CompletionTokens: int(m.CandidatesTokenCount + m.ThoughtsTokenCount),
		TotalTokens:      int(m.TotalTokenCount),
	}
}
