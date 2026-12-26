// Package condition evaluates the expr-lang expressions of edge conditions, event filters and
// logic/if (ADR-0015) under a time limit.
//
// expr has no time limit of its own. Loops are the only way an expression can run long, so the body
// of every loop is wrapped in a call that checks the deadline (ADR-0050).
package condition

import (
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/conf"
	"github.com/expr-lang/expr/vm"
	"github.com/expr-lang/expr/vm/runtime"
)

// DefaultTimeout is how long one evaluation may take. Edge conditions run inside the workflow's
// actor, which handles no other message meanwhile.
const DefaultTimeout = 5 * time.Second

const stepFunction = "__step"

// ErrTimeout is returned when an evaluation passes its time limit.
var ErrTimeout = errors.New("the expression took too long")

// Eval compiles and runs code against env, within DefaultTimeout.
func Eval(code string, env map[string]any) (any, error) {
	return eval(code, env, DefaultTimeout)
}

// EvalBool is Eval for an expression that must return true or false.
func EvalBool(code string, env map[string]any) (bool, error) {
	result, err := eval(code, env, DefaultTimeout, expr.AsBool())
	if err != nil {
		return false, err
	}
	value, ok := result.(bool)
	if !ok {
		return false, fmt.Errorf("expression %q did not return bool, got %T", code, result)
	}
	return value, nil
}

// CheckBool compiles code, which must return true or false, without running it. env has the names it can use.
func CheckBool(code string, env map[string]any) error {
	_, err := compile(code, env, func() error { return nil }, expr.AsBool())
	return err
}

func eval(code string, env map[string]any, timeout time.Duration, opts ...expr.Option) (any, error) {
	var deadline time.Time
	step := func() error {
		if time.Now().After(deadline) {
			return ErrTimeout
		}
		return nil
	}
	program, err := compile(code, env, step, opts...)
	if err != nil {
		return nil, err
	}
	deadline = time.Now().Add(timeout)
	result, err := expr.Run(program, env)
	if err != nil {
		// expr keeps only the text of an error returned by a function.
		if step() != nil {
			err = ErrTimeout
		}
		return nil, fmt.Errorf("failed to evaluate expression %q: %w", code, err)
	}
	return result, nil
}

func compile(code string, env map[string]any, step func() error, opts ...expr.Option) (*vm.Program, error) {
	opts = append([]expr.Option{expr.Env(env)}, append(opts, LoopSteps(step), expr.DisableBuiltin("uniq"),
		expr.Function("uniq", func(args ...any) (any, error) { return uniq(args[0], step) }, new(func(any) []any)),
	)...)
	program, err := expr.Compile(code, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to compile expression %q: %w", code, err)
	}
	return program, nil
}

// LoopSteps is an expr option that calls step on every pass of map, filter, reduce and the other
// functions that take a predicate. An error from step stops the evaluation.
func LoopSteps(step func() error) expr.Option {
	call := expr.Function(stepFunction, func(args ...any) (any, error) {
		return args[0], step()
	}, new(func(any) any))
	patch := expr.Patch(stepLoops{})
	return func(c *conf.Config) {
		call(c)
		patch(c)
	}
}

// stepLoops wraps the body of every predicate in a call to stepFunction.
type stepLoops struct{}

// Visit implements ast.Visitor
func (stepLoops) Visit(node *ast.Node) {
	predicate, ok := (*node).(*ast.PredicateNode)
	if !ok {
		return
	}
	predicate.Node = &ast.CallNode{
		Callee:    &ast.IdentifierNode{Value: stepFunction},
		Arguments: []ast.Node{predicate.Node},
	}
}

// uniq is expr's built-in, which compares each item with every other one, checking the time.
func uniq(list any, step func() error) ([]any, error) {
	v := reflect.ValueOf(list)
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return nil, fmt.Errorf("cannot uniq %T", list)
	}
	out := []any{}
	for i := range v.Len() {
		if err := step(); err != nil {
			return nil, err
		}
		item := v.Index(i).Interface()
		if !contains(out, item) {
			out = append(out, item)
		}
	}
	return out, nil
}

func contains(items []any, item any) bool {
	for _, other := range items {
		if runtime.Equal(item, other) {
			return true
		}
	}
	return false
}
