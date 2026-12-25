package data

import (
	"cmp"
	"errors"
	"fmt"
	"math/big"
	"strconv"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	opCount         = "count"
	opCountDistinct = "countDistinct"
	opSum           = "sum"
	opAvg           = "avg"
	opMin           = "min"
	opMax           = "max"
	opFirst         = "first"
	opLast          = "last"
	opList          = "list"
)

// errNotNumber is wrapped when sum or avg meets a value that is not a number
var errNotNumber = errors.New("is not a number: use convert first")

func aggregateMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		param("groupBy", "[]string", "Fields that form the groups. Default: one group with every item", nil),
		required("values", typeList, "What to compute per group: a list of {op, field, as}. op is count, countDistinct, sum, avg, min, max, first, last or list. as is the name of the result, by default op_field"),
	}, nil)
}

type aggregation struct{ op, field, as string }

type group struct {
	fields map[string]any
	totals []accumulator
}

func aggregateItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	by, err := r.names("groupBy")
	if err != nil {
		return nil, err
	}
	aggregations, err := r.aggregations(by)
	if err != nil {
		return nil, err
	}
	var order []*group
	groups := map[string]*group{}
	if len(by) == 0 { // the total of an empty list is still one item
		g := newGroup(nil, nil, aggregations)
		order, groups[""] = append(order, g), g
	}
	err = items.each(func(i int, item any) error {
		key, _ := fieldsKey(item, by)
		g := groups[key]
		if g == nil {
			g = newGroup(item, by, aggregations)
			order, groups[key] = append(order, g), g
			if err := r.hold(len(by)+groupCost*len(aggregations), len(key)); err != nil {
				return fmt.Errorf("%d groups: %w", len(order), err)
			}
		}
		for j, a := range aggregations {
			held, err := g.totals[j].add(item, a)
			if err != nil {
				return fmt.Errorf("item %d: %w", i, err)
			}
			if err := r.hold(held.values, held.text); err != nil {
				return fmt.Errorf("%s: %w", a.as, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return r.emit(func(add func(any) error) error {
		for _, g := range order {
			for j, a := range aggregations {
				v, err := g.totals[j].result(a.op)
				if err != nil {
					return fmt.Errorf("%s: %w", a.as, err)
				}
				g.fields[a.as] = v
			}
			// first, last and several lists can repeat the same data.
			cost := sizeOf(g.fields)
			if err := r.budget.spend(cost.values, cost.text); err != nil {
				return err
			}
			if err := add(g.fields); err != nil {
				return err
			}
		}
		return nil
	})
}

// groupCost is what one running total counts as in memory, in values. Measured: 100,000 groups with two
// exact sums took the process to 200 MB.
const groupCost = 6

func newGroup(item any, by []string, aggregations []aggregation) *group {
	g := &group{fields: make(map[string]any, len(by)+len(aggregations)), totals: make([]accumulator, len(aggregations))}
	for _, f := range by {
		g.fields[lastSegment(f)], _ = lookup(item, f)
	}
	return g
}

func (r *run) aggregations(by []string) ([]aggregation, error) {
	items, err := r.objects("values")
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("%w: values needs at least one {op, field, as}", ErrInput)
	}
	taken, err := groupNames(by)
	if err != nil {
		return nil, err
	}
	out := make([]aggregation, len(items))
	for i, item := range items {
		a, err := newAggregation(item)
		if err != nil {
			return nil, fmt.Errorf("values[%d]: %w", i, err)
		}
		if taken[a.as] {
			return nil, fmt.Errorf("%w: values[%d]: the name %s is already used: set as", ErrInput, i, a.as)
		}
		taken[a.as] = true
		out[i] = a
	}
	return out, nil
}

// groupNames returns the names the groupBy fields are written as, which must differ.
func groupNames(by []string) (map[string]bool, error) {
	taken := map[string]bool{}
	for _, f := range by {
		if name := lastSegment(f); taken[name] {
			return nil, fmt.Errorf("%w: two groupBy fields are named %s", ErrInput, name)
		}
		taken[lastSegment(f)] = true
	}
	return taken, nil
}

func newAggregation(item map[string]any) (aggregation, error) {
	a := aggregation{}
	a.op, _ = item["op"].(string)
	a.field, _ = item["field"].(string)
	a.as, _ = item["as"].(string)
	switch a.op {
	case opCount, opFirst, opLast, opList: // without field these work on whole items
	case opCountDistinct, opSum, opAvg, opMin, opMax:
		if a.field == "" {
			return a, fmt.Errorf("%w: %s needs a field", ErrInput, a.op)
		}
	default:
		return a, fmt.Errorf("%w: unknown op %q", ErrInput, a.op)
	}
	if a.as == "" {
		a.as = a.op
		if a.field != "" {
			a.as += "_" + lastSegment(a.field)
		}
	}
	return a, nil
}

// accumulator holds the running result of one aggregation in one group. Missing and null
// values are not counted, as in SQL.
type accumulator struct {
	count int
	sum   *big.Rat
	value any
	list  []any
	seen  map[string]struct{}
}

// add counts an item and returns how much more it now holds in memory.
func (t *accumulator) add(item any, a aggregation) (size, error) {
	v := item
	if a.field != "" {
		v, _ = lookup(item, a.field)
	}
	if v == nil {
		return size{}, nil
	}
	distinct, before := len(t.seen), sizeOfHeld(t.value)
	if err := t.include(v, a); err != nil {
		return size{}, err
	}
	switch a.op {
	case opCountDistinct:
		if len(t.seen) > distinct {
			return sizeOf(v), nil
		}
	case opList:
		return sizeOf(v), nil
	case opMin, opMax, opFirst, opLast:
		after := sizeOfHeld(t.value)
		return size{after.values - before.values, after.text - before.text}, nil
	}
	return size{}, nil
}

func sizeOfHeld(v any) size {
	if v == nil {
		return size{}
	}
	return sizeOf(v)
}

func (t *accumulator) include(v any, a aggregation) error {
	t.count++
	switch a.op {
	case opCountDistinct:
		if t.seen == nil {
			t.seen = map[string]struct{}{}
		}
		t.seen[keyOf(v)] = struct{}{}
	case opSum, opAvg:
		n, ok := exact(v)
		if !ok {
			return fmt.Errorf("%s %w (got %s)", a.field, errNotNumber, typeName(v))
		}
		if t.sum == nil {
			t.sum = new(big.Rat)
		}
		t.sum.Add(t.sum, n)
	case opMin, opMax:
		return t.extreme(v, a)
	case opFirst:
		if t.count == 1 {
			t.value = v
		}
	case opLast:
		t.value = v
	case opList:
		t.list = append(t.list, v)
	}
	return nil
}

// extreme keeps the smallest or largest value. ISO dates are text and compare in date order.
func (t *accumulator) extreme(v any, a aggregation) error {
	c, err := compareSame(v, t.value)
	if err != nil {
		return fmt.Errorf("%s: %w", a.field, err)
	}
	if t.value == nil || (a.op == opMin && c < 0) || (a.op == opMax && c > 0) {
		t.value = v
	}
	return nil
}

func compareSame(v, current any) (int, error) {
	switch x := v.(type) {
	case int, float64:
		switch current.(type) {
		case nil:
			return 0, nil
		case int, float64:
			return compareNumbers(x, current), nil
		}
	case string:
		switch y := current.(type) {
		case nil:
			return 0, nil
		case string:
			return cmp.Compare(x, y), nil
		}
	default:
		return 0, fmt.Errorf("%w: min and max need numbers or text, got %s", ErrInput, typeName(v))
	}
	return 0, fmt.Errorf("%w: min and max cannot compare %s with %s", ErrInput, typeName(v), typeName(current))
}

func (t *accumulator) result(op string) (any, error) {
	switch op {
	case opCount:
		return t.count, nil
	case opCountDistinct:
		return len(t.seen), nil
	case opSum:
		if t.sum == nil {
			return 0, nil
		}
		return number(t.sum)
	case opAvg:
		if t.sum == nil {
			return nil, nil
		}
		return number(new(big.Rat).Quo(t.sum, new(big.Rat).SetInt64(int64(t.count))))
	case opList:
		if t.list == nil {
			return []any{}, nil
		}
		return t.list, nil
	}
	return t.value, nil
}

// exact reads a number as the decimal it is written as, so 0.1 + 0.2 adds up to 0.3.
func exact(v any) (*big.Rat, bool) {
	switch n := v.(type) {
	case int:
		return new(big.Rat).SetInt64(int64(n)), true
	case float64:
		return new(big.Rat).SetString(strconv.FormatFloat(n, 'g', -1, 64))
	}
	return nil, false
}

func number(r *big.Rat) (any, error) {
	if r.IsInt() && r.Num().IsInt64() {
		return int(r.Num().Int64()), nil
	}
	f, _ := r.Float64()
	return finite(f)
}

// compareNumbers orders two numbers, without rounding large integers.
func compareNumbers(a, b any) int {
	x, xInt := a.(int)
	y, yInt := b.(int)
	if xInt && yInt {
		return cmp.Compare(x, y)
	}
	return cmp.Compare(toFloat(a), toFloat(b))
}

func toFloat(v any) float64 {
	if n, ok := v.(int); ok {
		return float64(n)
	}
	f, _ := v.(float64)
	return f
}
