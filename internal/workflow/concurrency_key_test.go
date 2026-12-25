package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConcurrencyKey(t *testing.T) {
	input := map[string]any{
		"customerId": "acme",
		"region":     "BR",
		"account":    map[string]any{"id": float64(12345678)},
		"items":      []any{1, 2},
	}
	tests := []struct {
		name       string
		expression string
		input      map[string]any
		want       string
		wantErr    bool
	}{
		{name: "no expression", input: input},
		{name: "a field", expression: "input.customerId", input: input, want: "acme"},
		{name: "a nested number", expression: "input.account.id", input: input, want: "12345678"},
		{name: "fields together", expression: `lower(input.region) + ":" + input.customerId`, input: input, want: "br:acme"},
		{name: "a missing field", expression: "input.userId", input: input},
		{name: "no input", expression: "input.customerId"},
		{name: "a missing parent", expression: "input.user.id", input: input, wantErr: true},
		{name: "a list", expression: "input.items", input: input, wantErr: true},
		{name: "a function that loops", expression: "map(input.items, # * 2)", input: input, wantErr: true},
		{name: "not an expression", expression: "input.", input: input, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ConcurrencyKey(tt.expression, tt.input)

			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantErr, err != nil, "error: %v", err)
		})
	}
}

func TestConcurrencyPriority(t *testing.T) {
	input := map[string]any{"plan": "paid", "level": float64(7), "part": 2.9, "big": float64(1e12)}
	tests := []struct {
		name       string
		expression string
		want       int
		wantErr    bool
	}{
		{name: "no expression"},
		{name: "a constant", expression: "-5", want: -5},
		{name: "a field", expression: "input.level", want: 7},
		{name: "a condition", expression: `input.plan == "paid" ? 60 : 0`, want: 60},
		{name: "a fraction", expression: "input.part", want: 2},
		{name: "above the highest", expression: "input.big", want: MaxPriority},
		{name: "below the lowest", expression: "-input.big", want: -MaxPriority},
		{name: "a missing field", expression: "input.urgency"},
		{name: "a text", expression: "input.plan", wantErr: true},
		{name: "not a number", expression: "0.0 / 0.0", wantErr: true},
		{name: "a missing parent", expression: "input.user.level", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ConcurrencyPriority(tt.expression, input)

			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantErr, err != nil, "error: %v", err)
		})
	}
}
