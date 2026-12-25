package workflow

import (
	"fmt"
	"strconv"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
)

// inputExpressionOptions leave out the functions that loop, such as map and filter: the workflow
// supervisor evaluates the concurrency key, and a slow one would hold every other trigger.
var inputExpressionOptions = []expr.Option{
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
	value, err := evaluateOnInput(expression, input)
	if err != nil {
		return "", fmt.Errorf("concurrency key: %w", err)
	}
	return value, nil
}

// evaluateOnInput returns the value of an expression over the trigger input as text, "" when there
// is none.
func evaluateOnInput(expression string, input map[string]any) (string, error) {
	if input == nil {
		input = map[string]any{}
	}
	env := map[string]any{"input": input}
	program, err := compileOnInput(expression)
	if err != nil {
		return "", err
	}
	value, err := expr.Run(program, env)
	if err != nil {
		return "", fmt.Errorf("failed to evaluate %q: %w", expression, err)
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
		return "", fmt.Errorf("%q is a %T, not a text, number or boolean", expression, value)
	}
}

func compileOnInput(expression string) (*vm.Program, error) {
	env := map[string]any{"input": map[string]any{}}
	program, err := expr.Compile(expression, append([]expr.Option{expr.Env(env)}, inputExpressionOptions...)...)
	if err != nil {
		return nil, fmt.Errorf("invalid expression %q: %w", expression, err)
	}
	return program, nil
}
