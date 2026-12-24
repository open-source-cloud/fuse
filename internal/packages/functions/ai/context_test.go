package ai

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/genai"
)

// textTurn builds a turn of about ten tokens.
func textTurn(role string) *genai.Content {
	return &genai.Content{Role: role, Parts: []*genai.Part{{Text: strings.Repeat("x", 10*approxCharsPerToken)}}}
}

func TestContextStrategyOrDefault(t *testing.T) {
	t.Parallel()
	assert.Equal(t, contextStrategyDropOldest, contextStrategyOrDefault(""))
	assert.Equal(t, contextStrategyDropOldest, contextStrategyOrDefault("nonsense"))
	assert.Equal(t, contextStrategySummarize, contextStrategyOrDefault("summarize"))
}

func TestTrimStart(t *testing.T) {
	t.Parallel()
	const user, llmTurn = genai.RoleUser, genai.RoleModel
	system := textTurn(user)
	// The task, then two rounds of a model turn and its tool results: 60 tokens with the system prompt.
	rounds := []*genai.Content{textTurn(user), textTurn(llmTurn), textTurn(user), textTurn(llmTurn), textTurn(user)}
	tests := []struct {
		name     string
		contents []*genai.Content
		budget   int
		want     int
	}{
		{name: "no budget", contents: rounds, budget: 0, want: 1},
		{name: "fits", contents: rounds, budget: 1000, want: 1},
		{name: "drops the oldest round", contents: rounds, budget: 40, want: 3},
		{name: "never cuts between a call and its result", contents: rounds, budget: 50, want: 3},
		{name: "keeps the latest round over budget", contents: rounds, budget: 5, want: 3},
		{name: "only the task", contents: rounds[:1], budget: 5, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, trimStart(system, tt.contents, tt.budget))
		})
	}
}

func TestEstimateTokens_CountsCallsAndResults(t *testing.T) {
	t.Parallel()
	args := map[string]any{"q": strings.Repeat("x", 40)}
	call := &genai.Content{Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "f", Args: args}}}}
	result := &genai.Content{Parts: []*genai.Part{{FunctionResponse: &genai.FunctionResponse{Name: "f", Response: args}}}}

	assert.GreaterOrEqual(t, estimateTokens(call), 10)
	assert.GreaterOrEqual(t, estimateTokens(result), 10)
	assert.Zero(t, estimateTokens(nil))
}
