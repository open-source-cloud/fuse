package workflow

import (
	"fmt"
	"math"
	"strconv"

	"github.com/expr-lang/expr"
)

// queueExpressionOptions leave out the functions that loop, such as map and filter: they are
// evaluated before the workflow starts, and a slow one would hold back the starts of others.
var queueExpressionOptions = []expr.Option{
	expr.DisableAllBuiltins(),
	expr.EnableBuiltin("string"),
	expr.EnableBuiltin("int"),
	expr.EnableBuiltin("lower"),
	expr.EnableBuiltin("upper"),
	expr.EnableBuiltin("trim"),
}

// MaxPriority is the highest priority of an execution, and -MaxPriority the lowest.
const MaxPriority = 1000

// ConcurrencyKey evaluates the key of a workflow's concurrency limit or debounce (e.g.
// "input.customerId") against the trigger input. It returns "" when there is no expression or no
// value, and also with an error, so those executions share one limit.
func ConcurrencyKey(expression string, input map[string]any) (string, error) {
	value, err := evalQueueExpression(expression, input)
	if err != nil {
		return "", err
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

// ConcurrencyPriority evaluates the priority of an execution against the trigger input. A number out
// of range becomes the nearest one in it, and a fraction is cut off. It returns 0 when there is no
// expression or no value, and also with an error.
func ConcurrencyPriority(expression string, input map[string]any) (int, error) {
	value, err := evalQueueExpression(expression, input)
	if err != nil || value == nil {
		return 0, err
	}
	number, ok := toFloat64(value)
	if !ok || math.IsNaN(number) {
		return 0, fmt.Errorf("priority %q is %v, not a number", expression, value)
	}
	return int(max(-MaxPriority, min(MaxPriority, number))), nil
}

func evalQueueExpression(expression string, input map[string]any) (any, error) {
	if expression == "" {
		return nil, nil
	}
	if input == nil {
		input = map[string]any{}
	}
	env := map[string]any{"input": input}
	program, err := expr.Compile(expression, append([]expr.Option{expr.Env(env)}, queueExpressionOptions...)...)
	if err != nil {
		return nil, fmt.Errorf("invalid expression %q: %w", expression, err)
	}
	value, err := expr.Run(program, env)
	if err != nil {
		return nil, fmt.Errorf("failed to evaluate %q: %w", expression, err)
	}
	return value, nil
}

// checkQueueExpression reports an expression that could never be evaluated.
func checkQueueExpression(expression string) error {
	if expression == "" {
		return nil
	}
	env := map[string]any{"input": map[string]any{}}
	_, err := expr.Compile(expression, append([]expr.Option{expr.Env(env)}, queueExpressionOptions...)...)
	return err
}
