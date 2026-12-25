package condition

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// An expression comes from whoever writes a workflow. It gives a value or an error, and it ends.
func FuzzEval_anyExpression_ends(f *testing.F) {
	for _, code := range []string{
		`a > 1 && b == "x"`, `list[0].name ?? "none"`, `filter(list, .n > 1)`, `uniq([1, 1, 2])`,
		`map(1..100, # * 2)`, `len(b) > 0 ? a : missing`, `sum(map(list, .n)) / 0`, `b matches "^x+$"`, `repeat(b, 1000)`,
	} {
		f.Add(code)
	}
	const limit = 100 * time.Millisecond
	f.Fuzz(func(t *testing.T, code string) {
		env := map[string]any{"a": 1, "b": "x", "list": []any{map[string]any{"n": 1, "name": "one"}, map[string]any{"n": 2}}}
		begun := time.Now()

		_, _ = eval(code, env, limit)

		assert.Less(t, time.Since(begun), 50*limit)
	})
}
