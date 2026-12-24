package ai

import (
	"encoding/json"
	"slices"

	"google.golang.org/genai"
)

const (
	// contextStrategyDropOldest drops the oldest middle turns when over budget (deterministic).
	contextStrategyDropOldest = "drop-oldest"
	// contextStrategySummarize replaces dropped turns with a single LLM-generated summary
	// (opt-in; introduces an extra model call and nondeterminism — ADR-0028).
	contextStrategySummarize = "summarize"
	// approxCharsPerToken is the heuristic used by estimateTokens. It is a coarse budget guard,
	// not exact billing; centralized so a real tokenizer can replace it later.
	approxCharsPerToken = 4
	// headTurns is how many leading turns are always kept: the user message with the task.
	headTurns = 1
)

// contextStrategyOrDefault normalizes the configured strategy, defaulting to drop-oldest.
func contextStrategyOrDefault(s string) string {
	if s == contextStrategySummarize {
		return contextStrategySummarize
	}
	return contextStrategyDropOldest
}

// estimateTokens approximates the token count of some turns (~4 chars/token), counting text, tool
// calls and tool results.
func estimateTokens(contents ...*genai.Content) int {
	chars := 0
	for _, c := range contents {
		if c == nil {
			continue
		}
		for _, p := range c.Parts {
			chars += partChars(p)
		}
	}
	return chars / approxCharsPerToken
}

func partChars(p *genai.Part) int {
	switch {
	case p == nil:
		return 0
	case p.FunctionCall != nil:
		return len(p.FunctionCall.Name) + jsonLen(p.FunctionCall.Args)
	case p.FunctionResponse != nil:
		return jsonLen(p.FunctionResponse.Response)
	default:
		return len(p.Text)
	}
}

func jsonLen(v map[string]any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}

// trimStart returns the index of the first turn after the head to keep so that the conversation fits
// budget tokens (ADR-0028). headTurns means nothing is dropped. The cut always lands on a model turn,
// so a tool result never loses its call, and the latest model turn and what follows it are kept even
// when they alone exceed the budget.
func trimStart(system *genai.Content, contents []*genai.Content, budget int) int {
	if budget <= 0 || len(contents) <= headTurns {
		return headTurns
	}
	head := append([]*genai.Content{system}, contents[:headTurns]...)
	start := headTurns
	for i := headTurns; i < len(contents); i++ {
		if contents[i].Role != genai.RoleModel {
			continue
		}
		start = i
		if estimateTokens(slices.Concat(head, contents[i:])...) <= budget {
			break
		}
	}
	return start
}
