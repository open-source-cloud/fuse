package data

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runFor(t *testing.T, limit time.Duration, input map[string]any) *run {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)
	in, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)
	return newRun(ctx, in)
}

func numbers(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func TestExpression_LoopsStopAtTheDeadline(t *testing.T) {
	loops := map[string]string{
		"nested all": `all(data, all(data, all(data, true)))`,
		// Not "> 0": expr stops such a count at the first match, and the loop ends too soon.
		"nested count":  `count(data, count(data, count(data, true) % 2 == 1) % 2 == 1)`,
		"nested reduce": `reduce(data, reduce(data, reduce(data, # + #acc, 0), 0), 0)`,
		"nested uniq":   `all(data, len(uniq(data)) > 0)`,
	}
	for name, code := range loops {
		t.Run(name, func(t *testing.T) {
			r := runFor(t, 100*time.Millisecond, map[string]any{"data": numbers(100_000), "expression": code})
			start := time.Now()

			_, err := transformData(r)

			require.ErrorIs(t, err, ErrTimeout)
			assert.Less(t, time.Since(start), 5*time.Second)
		})
	}
}

func TestExpression_MemoryIsBounded(t *testing.T) {
	tests := map[string]string{
		"large range":        `1..1000000000`,
		"text that doubles":  `reduce(1..60, #acc + #acc, "xxxxxxxx")`,
		"repeat":             `repeat("x", 1000000000)`,
		"lists that double":  `reduce(1..60, [#acc, #acc], [1])`,
		"text repeated":      `map(1..100000, data)`,
		"lists of all lists": `map(1..100000, 1..1000)`,
	}
	for name, code := range tests {
		t.Run(name, func(t *testing.T) {
			r := runFor(t, 20*time.Second, map[string]any{"data": strings.Repeat("y", 10_000), "expression": code})

			_, err := transformData(r)

			require.Error(t, err)
			assert.NotErrorIs(t, err, ErrTimeout)
		})
	}
}

func TestExpression_SkipDoesNotHideALimit(t *testing.T) {
	r := runFor(t, 20*time.Second, map[string]any{
		"items": numbers(1000), "values": map[string]any{"text": strings.Repeat("y", 1<<20)},
		"expression": "values.text", "onError": "skip",
	})

	_, err := mapItems(r)

	require.ErrorIs(t, err, ErrTooLarge)
}

func TestExpression_SizeOfTheCode(t *testing.T) {
	r := runFor(t, time.Second, nil)

	_, err := r.compile("e", strings.Repeat("1", maxExpressionLength+1), dataEnv)
	require.ErrorIs(t, err, ErrInput)

	_, err = r.compile("e", "1"+strings.Repeat("+1", maxExpressionNodes), dataEnv)
	require.ErrorIs(t, err, ErrExpression)
}

func TestExpression_HasNoAccessToTheHost(t *testing.T) {
	t.Setenv("FUSE_TEST_SECRET", "hunter2")
	for _, code := range []string{`env("FUSE_TEST_SECRET")`, `$env.FUSE_TEST_SECRET`, `os.Getenv("FUSE_TEST_SECRET")`, `readFile("/etc/passwd")`, `import("os")`} {
		r := runFor(t, time.Second, map[string]any{"data": 1, "expression": code})
		out, err := transformData(r)
		if err == nil {
			assert.Nil(t, out["result"], code)
		}
	}
}

func TestJoin_RowsThatMultiplyAreBounded(t *testing.T) {
	same := make([]any, 5000)
	for i := range same {
		same[i] = map[string]any{"k": 1, "n": i}
	}
	r := runFor(t, 20*time.Second, map[string]any{"left": same, "right": same, "on": "k"})

	_, err := joinItems(r)

	require.ErrorIs(t, err, ErrTooLarge)
}

func TestClean_DeepData(t *testing.T) {
	var v any = 1
	for range maxDepth + 1 {
		v = []any{v}
	}
	b := newBudget()

	_, err := b.clean(v)

	require.ErrorIs(t, err, ErrTooLarge)
}
