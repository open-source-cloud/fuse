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
