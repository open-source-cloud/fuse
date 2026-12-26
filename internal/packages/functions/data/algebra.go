package data

import (
	"errors"
	"fmt"
	"math"

	"gonum.org/v1/gonum/mat"
	"gonum.org/v1/gonum/optimize/convex/lp"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// maxMatrixSide caps the rows and columns of a matrix. The work grows with the cube of it.
	maxMatrixSide = 500
	// maxVariables and maxConstraints keep a plan solvable in seconds. The solver cannot be stopped.
	maxVariables   = 100
	maxConstraints = 100

	matMultiply    = "multiply"
	matTranspose   = "transpose"
	matInverse     = "inverse"
	matDeterminant = "determinant"
	matSolve       = "solve"

	goalMaximize = "maximize"
	goalMinimize = "minimize"
)

func matrixMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		required("op", typeString, "multiply (a times b), transpose, inverse, determinant or solve (finds x where a times x is b)").OneOf(matMultiply, matTranspose, matInverse, matDeterminant, matSolve),
		required("a", typeList, "A matrix as a list of rows, e.g. [[1, 2], [3, 4]]"),
		param("b", typeList, "The second matrix, for multiply and solve", nil),
	}, []workflow.ParameterSchema{
		param("result", typeAny, "A matrix as a list of rows, or a number for determinant", nil),
	})
}

func (r *run) matrix(name string) (*mat.Dense, error) {
	rows, err := r.list(name)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || len(rows) > maxMatrixSide {
		return nil, fmt.Errorf("%w: %s must have from 1 to %d rows", ErrInput, name, maxMatrixSide)
	}
	var out *mat.Dense
	for i, v := range rows {
		row, ok := v.([]any)
		if !ok || len(row) == 0 || len(row) > maxMatrixSide {
			return nil, fmt.Errorf("%w: %s[%d] must be a list of 1 to %d numbers", ErrInput, name, i, maxMatrixSide)
		}
		if out == nil {
			out = mat.NewDense(len(rows), len(row), nil)
		}
		if _, columns := out.Dims(); columns != len(row) {
			return nil, fmt.Errorf("%w: every row of %s must have the same length", ErrInput, name)
		}
		for j, cell := range row {
			switch cell.(type) {
			case int, float64:
				out.Set(i, j, toFloat(cell))
			default:
				return nil, fmt.Errorf("%w: %s[%d][%d] must be a number, got %s", ErrInput, name, i, j, typeName(cell))
			}
		}
	}
	return out, nil
}

func matrix(r *run) (map[string]any, error) {
	op, err := r.text("op")
	if err != nil {
		return nil, err
	}
	a, err := r.matrix("a")
	if err != nil {
		return nil, err
	}
	rows, columns := a.Dims()
	var b *mat.Dense
	switch op {
	case matMultiply, matSolve:
		if b, err = r.matrix("b"); err != nil {
			return nil, err
		}
	case matTranspose, matInverse, matDeterminant:
	default:
		return nil, fmt.Errorf("%w: unknown op %q", ErrInput, op)
	}
	if op != matMultiply && op != matTranspose && rows != columns {
		return nil, fmt.Errorf("%w: %s needs as many rows as columns, got %d and %d", ErrInput, op, rows, columns)
	}
	if b != nil {
		needed := columns // of a, which equals rows for solve
		if got, _ := b.Dims(); got != needed {
			return nil, fmt.Errorf("%w: b must have %d rows, got %d", ErrInput, needed, got)
		}
	}
	out := &mat.Dense{}
	switch op {
	case matMultiply:
		out.Mul(a, b)
	case matTranspose:
		out.CloneFrom(a.T())
	case matDeterminant:
		result, err := finite(mat.Det(a))
		return map[string]any{"result": result}, err
	case matInverse:
		err = out.Inverse(a)
	case matSolve:
		err = out.Solve(a, b)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: a has no exact answer, because a row can be computed from the others or almost", ErrInput)
	}
	result, err := listOf(out)
	return map[string]any{"result": result}, err
}

func listOf(m *mat.Dense) ([]any, error) {
	rows, columns := m.Dims()
	out := make([]any, rows)
	for i := range rows {
		row := make([]any, columns)
		for j := range columns {
			v, err := finite(m.At(i, j))
			if err != nil {
				return nil, err
			}
			row[j] = v
		}
		out[i] = row
	}
	return out, nil
}

func optimizeMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		param("goal", typeString, "maximize (default) or minimize", goalMaximize).OneOf(goalMaximize, goalMinimize),
		required("objective", typeObject, "What each unit of a variable is worth, as {variable: number}, e.g. {\"tables\": 40, \"chairs\": 25}"),
		required("constraints", typeList, "The limits: a list of {terms, op, value}, e.g. {\"terms\": {\"tables\": 3, \"chairs\": 1}, \"op\": \"<=\", \"value\": 120}. op is <=, >= or =. name is optional"),
		param("bounds", typeObject, "Smallest and largest value of a variable, as {variable: {min, max}}. min is 0 by default", nil),
	}, []workflow.ParameterSchema{
		param("values", typeObject, "The best value of each variable. They can have decimals", nil),
		param("total", "float64", "The objective with these values", nil),
		param("constraints", typeList, "For each constraint: name, used and slack, which is how much is left of it", nil),
	})
}

type constraint struct {
	name  string
	terms map[string]float64
	op    string
	value float64
}

// plan is a linear program: the best values of some variables within limits.
type plan struct {
	names       []string
	index       map[string]int
	worth       []float64
	low         []float64
	constraints []constraint
	// caps are the upper bounds, solved as constraints but not reported.
	caps []constraint
}

func numbersIn(name string, m map[string]any) (map[string]float64, error) {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		switch v.(type) {
		case int, float64:
			out[k] = toFloat(v)
		default:
			return nil, fmt.Errorf("%w: %s.%s must be a number, got %s", ErrInput, name, k, typeName(v))
		}
	}
	return out, nil
}

func (p *plan) variable(name string) int {
	i, found := p.index[name]
	if !found {
		i = len(p.names)
		p.index[name] = i
		p.names, p.worth, p.low = append(p.names, name), append(p.worth, 0), append(p.low, 0)
	}
	return i
}

func (r *run) plan() (*plan, error) {
	objective, err := r.object("objective")
	if err != nil {
		return nil, err
	}
	worth, err := numbersIn("objective", objective)
	if err != nil {
		return nil, err
	}
	p := &plan{index: map[string]int{}}
	for _, name := range sortedKeys(objective) {
		p.worth[p.variable(name)] = worth[name]
	}
	specs, err := r.objects("constraints")
	if err != nil {
		return nil, err
	}
	for i, spec := range specs {
		c, err := newConstraint(i, spec)
		if err != nil {
			return nil, err
		}
		for _, name := range sortedKeys(spec["terms"].(map[string]any)) {
			p.variable(name)
		}
		p.constraints = append(p.constraints, c)
	}
	bounds, err := r.object("bounds")
	if err != nil {
		return nil, err
	}
	for _, name := range sortedKeys(bounds) {
		if err := p.bound(name, bounds[name]); err != nil {
			return nil, err
		}
	}
	if len(p.names) == 0 || len(p.names) > maxVariables || len(p.constraints)+len(p.caps) > maxConstraints {
		return nil, fmt.Errorf("%w: optimize works with 1 to %d variables and up to %d constraints, counting each max", ErrInput, maxVariables, maxConstraints)
	}
	return p, nil
}

func newConstraint(i int, spec map[string]any) (constraint, error) {
	c := constraint{}
	where := fmt.Sprintf("constraints[%d]", i)
	c.name, _ = spec["name"].(string)
	if c.name == "" {
		c.name = where
	}
	terms, _ := spec["terms"].(map[string]any)
	var err error
	if c.terms, err = numbersIn(where+".terms", terms); err != nil {
		return c, err
	}
	used := false
	for _, n := range c.terms {
		used = used || n != 0
	}
	if !used {
		return c, fmt.Errorf("%w: %s.terms needs at least one variable with a number other than 0", ErrInput, where)
	}
	c.op, _ = spec["op"].(string)
	if c.op != "<=" && c.op != ">=" && c.op != "=" {
		return c, fmt.Errorf("%w: %s.op must be <=, >= or =", ErrInput, where)
	}
	switch spec["value"].(type) {
	case int, float64:
		c.value = toFloat(spec["value"])
	default:
		return c, fmt.Errorf("%w: %s.value must be a number", ErrInput, where)
	}
	return c, nil
}

func (p *plan) bound(name string, v any) error {
	i, found := p.index[name]
	if !found {
		return fmt.Errorf("%w: bounds.%s is not a variable of the objective or a constraint", ErrInput, name)
	}
	m, _ := v.(map[string]any)
	limits, err := numbersIn("bounds."+name, m)
	if err != nil {
		return err
	}
	for key := range limits {
		if key != "min" && key != "max" {
			return fmt.Errorf("%w: bounds.%s takes min and max", ErrInput, name)
		}
	}
	p.low[i] = limits["min"]
	high, capped := limits["max"]
	if !capped {
		return nil
	}
	if high < p.low[i] {
		return fmt.Errorf("%w: bounds.%s: max is below min", ErrInput, name)
	}
	p.caps = append(p.caps, constraint{terms: map[string]float64{name: 1}, op: "<=", value: high})
	return nil
}

func optimize(r *run) (map[string]any, error) {
	goal, err := r.choice("goal", goalMaximize, goalMinimize)
	if err != nil {
		return nil, err
	}
	p, err := r.plan()
	if err != nil {
		return nil, err
	}
	values, err := p.solve(goal == goalMaximize)
	if err != nil {
		return nil, err
	}
	named, total := map[string]any{}, 0.0
	for i, name := range p.names {
		named[name] = values[i]
		total += values[i] * p.worth[i]
	}
	limits := make([]any, len(p.constraints))
	for i, c := range p.constraints {
		used := 0.0
		for name, n := range c.terms {
			used += n * values[p.index[name]]
		}
		if math.Abs(used-c.value) > planTolerance*max(1, math.Abs(c.value)) && (c.op == "=" || (c.op == "<=") == (used > c.value)) {
			return nil, errNoPlan // the solver lost its precision: no answer is better than a wrong one
		}
		limits[i] = map[string]any{"name": c.name, "used": used, "slack": math.Abs(c.value - used)}
	}
	return map[string]any{"values": named, "total": total, "constraints": limits}, nil
}

const planTolerance = 1e-6

var (
	errUnbounded = fmt.Errorf("%w: nothing limits the objective: add a constraint or a max", ErrInput)
	errNoPlan    = errors.New("the solver found no reliable answer: check for constraints that repeat each other, or for numbers of very different sizes")
)

// solve writes the program in the form the solver takes: every variable from 0 up, and only equalities.
// An inequality gets one more variable, which is what is left of it.
func (p *plan) solve(maximize bool) ([]float64, error) {
	all := append(append([]constraint{}, p.constraints...), p.caps...)
	values := make([]float64, len(p.names))
	copy(values, p.low)

	// The solver refuses a variable that no constraint uses. Its best value is known anyway.
	var used []int
	for i, name := range p.names {
		limited := false
		for _, c := range all {
			limited = limited || c.terms[name] != 0
		}
		if limited {
			used = append(used, i)
		} else if gain := p.worth[i]; (maximize && gain > 0) || (!maximize && gain < 0) {
			return nil, errUnbounded
		}
	}
	if len(all) == 0 {
		return values, nil
	}
	slack := 0
	for _, c := range all {
		if c.op != "=" {
			slack++
		}
	}
	width := len(used) + slack
	if width < len(all) {
		return nil, errNoPlan
	}
	cost, a, b := make([]float64, width), mat.NewDense(len(all), width, nil), make([]float64, len(all))
	for j, i := range used {
		cost[j] = p.worth[i]
		if maximize {
			cost[j] = -cost[j]
		}
	}
	next := len(used)
	for row, c := range all {
		b[row] = c.value
		for j, i := range used {
			n := c.terms[p.names[i]]
			a.Set(row, j, n)
			b[row] -= n * p.low[i]
		}
		switch c.op {
		case "<=":
			a.Set(row, next, 1)
			next++
		case ">=":
			a.Set(row, next, -1)
			next++
		}
	}
	solution, err := simplex(cost, a, b)
	if err != nil {
		return nil, err
	}
	for j, i := range used {
		values[i] += solution[j]
	}
	return values, nil
}

func simplex(cost []float64, a *mat.Dense, b []float64) (x []float64, err error) {
	defer func() {
		if recover() != nil { // the solver panics on some numbers it cannot handle
			err = errNoPlan
		}
	}()
	_, x, err = lp.Simplex(cost, a, b, 0, nil)
	switch {
	case errors.Is(err, lp.ErrInfeasible):
		return nil, fmt.Errorf("%w: no values satisfy every constraint", ErrInput)
	case errors.Is(err, lp.ErrUnbounded):
		return nil, errUnbounded
	case err != nil:
		return nil, errNoPlan
	}
	return x, nil
}
