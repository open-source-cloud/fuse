package workflow

import (
	"fmt"
	"strconv"

	"github.com/expr-lang/expr"
)

// concurrencyKeyOptions leave out the functions that loop, such as map and filter: the workflow
// supervisor evaluates the key, and a slow one would hold every other trigger.
var concurrencyKeyOptions = []expr.Option{
	expr.DisableAllBuiltins(),
	expr.EnableBuiltin("string"),
	expr.EnableBuiltin("int"),
	expr.EnableBuiltin("lower"),
	expr.EnableBuiltin("upper"),
	expr.EnableBuiltin("trim"),
}

// ConcurrencyKey evaluates the key of a workflow's concurrency limit (e.g. "input.customerId")
// against the trigger input. It returns "" when there is no expression or no value, and also with
// an error, so those executions share one limit.
func ConcurrencyKey(expression string, input map[string]any) (string, error) {
	if expression == "" {
		return "", nil
	}
	if input == nil {
		input = map[string]any{}
	}
	env := map[string]any{"input": input}
	program, err := expr.Compile(expression, append([]expr.Option{expr.Env(env)}, concurrencyKeyOptions...)...)
	if err != nil {
		return "", fmt.Errorf("invalid concurrency key %q: %w", expression, err)
	}
	value, err := expr.Run(program, env)
	if err != nil {
		return "", fmt.Errorf("failed to evaluate concurrency key %q: %w", expression, err)
	}
	switch v := value.(type) {
	case nil:
		return "", nil
	case string:
		return v, nil
	case float64: // numbers of a JSON input
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case bool, int, int64:
		return fmt.Sprint(v), nil
	default:
		return "", fmt.Errorf("concurrency key %q is a %T, not a text, number or boolean", expression, value)
	}
}
