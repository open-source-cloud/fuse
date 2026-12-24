package condition

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEval(t *testing.T) {
	env := map[string]any{
		"total": 120.5,
		"items": []any{map[string]any{"sku": "a", "qty": 2}, map[string]any{"sku": "b", "qty": 0}},
		"tags":  []string{"x", "x", "y"},
		"mixed": []any{1, 1.0, "1", map[string]any{"a": 1}, map[string]any{"a": 1}},
	}
	tests := []struct {
		code string
		want any
	}{
		{code: "total > 100", want: true},
		{code: "any(items, .qty == 0)", want: true},
		{code: "len(filter(items, .qty > 0))", want: 1},
		{code: `map(items, {.sku})`, want: []any{"a", "b"}},
		{code: "reduce(items, #acc + .qty, 0)", want: 2},
		{code: "count(items, any(tags, # == 'y'))", want: 2},
		{code: "len(uniq(tags))", want: 2},
		{code: "len(uniq(mixed))", want: 3},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			got, err := Eval(tt.code, env)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestEval_StopsAtTheTimeLimit(t *testing.T) {
	list := make([]any, 100_000)
	for i := range list {
		list[i] = i
	}
	env := map[string]any{"list": list}
	for name, code := range map[string]string{
		"nested loops": "all(list, all(list, # >= 0))",
		"uniq":         "len(uniq(list)) > 0",
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()

			_, err := eval(code, env, 50*time.Millisecond)

			require.ErrorIs(t, err, ErrTimeout)
			assert.Less(t, time.Since(start), 2*time.Second)
		})
	}
}

func TestEvalBool_Errors(t *testing.T) {
	_, err := EvalBool("1 +", nil)
	require.ErrorContains(t, err, "failed to compile")

	_, err = EvalBool("name", map[string]any{"name": "text"})
	require.Error(t, err, "text is not a condition")
}
