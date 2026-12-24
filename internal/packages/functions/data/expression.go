package data

import (
	"errors"
	"fmt"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/types"
	"github.com/expr-lang/expr/vm"
)

// Expressions may come from workflow input or from a model (these functions are agent tools),
// so they run as untrusted code:
//   - the environment holds only the data given to the node: no functions of the engine, no
//     files, network or environment variables;
//   - length and syntax tree size are capped before compiling;
//   - expr's memory budget caps the lists, objects and text one evaluation creates;
//   - expr has no time limit, so every pass of a loop (map, filter, reduce, ...) calls step,
//     which stops the evaluation at the node's deadline;
//   - results are copied under the node's size budget.
const (
	maxExpressionLength = 10_000
	maxExpressionNodes  = 500
	maxExpressions      = 200
	expressionMemory    = maxValues
	stepFunction        = "__step"
)

// ErrExpression is wrapped by errors in an expression
var ErrExpression = errors.New("expression")

// expression is a compiled expression, bound to the run it was compiled for.
type expression struct {
	name    string
	program *vm.Program
	machine *vm.VM
	run     *run
}

// itemEnv and dataEnv are the variables of per item and whole data expressions.
var (
	itemEnv = types.Map{"item": types.Any, "index": types.Int, "values": types.Any}
	dataEnv = types.Map{"data": types.Any, "values": types.Any}
)

func (r *run) compile(name, code string, env types.Map) (*expression, error) {
	if strings.TrimSpace(code) == "" {
		return nil, fmt.Errorf("%w: %s is empty", ErrInput, name)
	}
	if len(code) > maxExpressionLength {
		return nil, fmt.Errorf("%w: %s is longer than %d characters", ErrInput, name, maxExpressionLength)
	}
	program, err := expr.Compile(code,
		expr.Env(env),
		expr.MaxNodes(maxExpressionNodes),
		expr.Function(stepFunction, func(args ...any) (any, error) {
			return args[0], r.step()
		}, new(func(any) any)),
		// The built-in uniq compares objects with every other one, without checking the time.
		expr.DisableBuiltin("uniq"),
		expr.Function("uniq", func(args ...any) (any, error) {
			return r.uniq(args[0])
		}, new(func(any) []any)),
		expr.Patch(stepLoops{}),
	)
	if err != nil {
		return nil, fmt.Errorf("%w %s: %w", ErrExpression, name, err)
	}
	return &expression{name: name, program: program, machine: &vm.VM{MemoryBudget: expressionMemory}, run: r}, nil
}

// eval runs the expression and returns its result as clean data.
func (e *expression) eval(env map[string]any) (any, error) {
	if err := e.run.step(); err != nil {
		return nil, err
	}
	v, err := e.machine.Run(e.program, env)
	if err != nil {
		if e.run.ctx.Err() != nil {
			return nil, ErrTimeout
		}
		return nil, fmt.Errorf("%w %s: %w", ErrExpression, e.name, err)
	}
	v, err = e.run.budget.clean(v)
	if err != nil {
		return nil, fmt.Errorf("%w %s: %w", ErrExpression, e.name, err)
	}
	return v, nil
}

func (r *run) uniq(v any) ([]any, error) {
	b := newBudget()
	c, err := b.clean(v)
	if err != nil {
		return nil, err
	}
	l, ok := c.([]any)
	if !ok {
		return nil, fmt.Errorf("uniq needs a list, got %s", typeName(c))
	}
	seen := make(map[string]struct{}, len(l))
	out := []any{}
	for _, item := range l {
		if err := r.step(); err != nil {
			return nil, err
		}
		key := keyOf(item)
		if _, found := seen[key]; !found {
			seen[key] = struct{}{}
			out = append(out, item)
		}
	}
	return out, nil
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

// fieldExpressions compiles an object of field name to expression, in field name order.
func (r *run) fieldExpressions(name string, env types.Map) ([]*expression, error) {
	fields, err := r.object(name)
	if err != nil {
		return nil, err
	}
	if len(fields) > maxExpressions {
		return nil, fmt.Errorf("%w: %s has more than %d fields", ErrInput, name, maxExpressions)
	}
	out := make([]*expression, 0, len(fields))
	for _, field := range sortedKeys(fields) {
		code, ok := fields[field].(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s.%s must be an expression in text", ErrInput, name, field)
		}
		e, err := r.compile(field, code, env)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// shape is what map and transform compute: one expression, or an object with one per field.
type shape struct {
	single *expression
	fields []*expression
}

func (r *run) shape(env types.Map) (*shape, error) {
	code, err := r.text("expression")
	if err != nil {
		return nil, err
	}
	fields, err := r.fieldExpressions("fields", env)
	if err != nil {
		return nil, err
	}
	if (code == "") == (len(fields) == 0) {
		return nil, fmt.Errorf("%w: set either expression or fields", ErrInput)
	}
	if code == "" {
		return &shape{fields: fields}, nil
	}
	single, err := r.compile("expression", code, env)
	return &shape{single: single}, err
}

// eval computes the shape. Fields are added to base when it is not nil.
func (s *shape) eval(env map[string]any, base map[string]any) (any, error) {
	if s.single != nil {
		return s.single.eval(env)
	}
	out := make(map[string]any, len(base)+len(s.fields))
	for k, v := range base {
		out[k] = v
	}
	for _, f := range s.fields {
		v, err := f.eval(env)
		if err != nil {
			return nil, err
		}
		out[f.name] = v
	}
	return out, nil
}
