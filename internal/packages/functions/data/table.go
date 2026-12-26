package data

import (
	"fmt"
	"math/big"
	"math/rand/v2"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// maxPivotColumns caps the columns pivot creates, which come from the data.
	maxPivotColumns = 1000

	fillValue    = "value"
	fillPrevious = "previous"
	fillMean     = "mean"

	defaultSample = 1000
)

func pivotMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		required("groupBy", "[]string", "Fields that identify a row of the result"),
		required("column", typeString, "Field whose values become the names of the new columns, e.g. month"),
		param("field", typeString, "Field to compute in each cell. Not needed for count", nil),
		param("op", typeString, "What to compute: sum (default), count, countDistinct, avg, min, max, first, last or list", opSum).OneOf(opSum, opCount, opCountDistinct, opAvg, opMin, opMax, opFirst, opLast, opList),
	}, []workflow.ParameterSchema{
		param("columns", "[]string", "The new columns, in order of first appearance", nil),
	})
}

type pivotRow struct {
	fields map[string]any
	cells  map[string]*accumulator
}

func pivotItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	by, err := r.names("groupBy")
	if err != nil {
		return nil, err
	}
	column, err := r.text("column")
	if err != nil {
		return nil, err
	}
	if len(by) == 0 || column == "" {
		return nil, fmt.Errorf("%w: groupBy and column are required", ErrInput)
	}
	field, err := r.text("field")
	if err != nil {
		return nil, err
	}
	op, err := r.choice("op", opSum, opCount, opCountDistinct, opAvg, opMin, opMax, opFirst, opLast, opList)
	if err != nil {
		return nil, err
	}
	cell, err := newAggregation(map[string]any{"op": op, "field": field})
	if err != nil {
		return nil, err
	}
	taken, err := groupNames(by)
	if err != nil {
		return nil, err
	}
	var order []*pivotRow
	rows, columns := map[string]*pivotRow{}, []string{}
	err = items.each(func(i int, item any) error {
		key, _ := fieldsKey(item, by)
		row := rows[key]
		if row == nil {
			row = &pivotRow{fields: newGroup(item, by, nil).fields, cells: map[string]*accumulator{}}
			order, rows[key] = append(order, row), row
			if err := r.hold(len(by)+groupCost, len(key)); err != nil {
				return fmt.Errorf("%d rows in the result: %w", len(order), err)
			}
		}
		v, _ := lookup(item, column)
		if v == nil {
			return fmt.Errorf("%w: item %d has no value in %s: use fill or filter first", ErrInput, i, column)
		}
		name := textOf(v)
		if !taken[name] {
			taken[name] = true
			columns = append(columns, name)
			if len(columns) > maxPivotColumns {
				return fmt.Errorf("%w: %s has more than %d values", ErrTooLarge, column, maxPivotColumns)
			}
		} else if _, isGroup := row.fields[name]; isGroup {
			return fmt.Errorf("%w: item %d would create a column named %s, which groupBy already has", ErrInput, i, name)
		}
		total := row.cells[name]
		if total == nil {
			total = &accumulator{}
			row.cells[name] = total
			if err := r.hold(groupCost, 0); err != nil {
				return err
			}
		}
		held, err := total.add(item, cell)
		if err != nil {
			return fmt.Errorf("item %d: %w", i, err)
		}
		return r.hold(held.values, held.text)
	})
	if err != nil {
		return nil, err
	}
	out, err := r.emit(func(add func(any) error) error {
		for _, row := range order {
			for _, name := range columns {
				row.fields[name] = nil
				if total := row.cells[name]; total != nil {
					v, err := total.result(cell.op)
					if err != nil {
						return fmt.Errorf("%s: %w", name, err)
					}
					row.fields[name] = v
				}
			}
			cost := sizeOf(row.fields)
			if err := r.budget.spend(cost.values, cost.text); err != nil {
				return err
			}
			if err := add(row.fields); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out["columns"] = columns
	return out, nil
}

func unpivotMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		required("fields", "[]string", "Columns that become rows, e.g. jan, feb, mar"),
		param("nameAs", typeString, "Field that receives the name of the column", "name"),
		param("valueAs", typeString, "Field that receives its value", "value"),
		param("keepNull", typeBool, "Also write a row for a missing or null value", false),
	}, nil)
}

func unpivotItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	fields, err := r.names("fields")
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("%w: fields is required", ErrInput)
	}
	nameAs, err := r.textOr("nameAs", "name")
	if err != nil {
		return nil, err
	}
	valueAs, err := r.textOr("valueAs", "value")
	if err != nil {
		return nil, err
	}
	keepNull, err := r.flag("keepNull", false)
	if err != nil {
		return nil, err
	}
	return r.emit(func(add func(any) error) error {
		return items.eachObject(func(i int, item map[string]any) error {
			base := item
			for _, f := range fields {
				base = without(base, f)
			}
			for _, name := range []string{nameAs, valueAs} {
				if _, exists := base[name]; exists || nameAs == valueAs {
					return fmt.Errorf("%w: item %d would have two fields named %s: set nameAs and valueAs", ErrInput, i, name)
				}
			}
			cost := sizeOf(base)
			for _, f := range fields {
				v, _ := lookup(item, f)
				if v == nil && !keepNull {
					continue
				}
				if err := r.budget.spend(cost.values+2, cost.text+len(f)); err != nil {
					return err
				}
				row := copyOf(base)
				row[nameAs], row[valueAs] = f, v
				if err := add(row); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

func fillMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		required("fields", "[]string", "Fields to fill where they are missing, null or empty text"),
		param("method", typeString, "value (default) writes value, previous repeats the last value before it, mean writes the average of the field", fillValue).OneOf(fillValue, fillPrevious, fillMean),
		param("value", typeAny, "What to write with method value", nil),
		param("groupBy", "[]string", "With previous and mean: fields that form the groups the value is taken from", nil),
	}, []workflow.ParameterSchema{
		param("filled", typeInt, "Number of values written", nil),
	})
}

// filler decides what goes in the empty fields. Each group has one accumulator per field.
type filler struct {
	run    *run
	fields []string
	by     []string
	op     string
	groups map[string][]accumulator
}

func isEmpty(v any) bool { return v == nil || v == "" }

func (f *filler) group(item any) ([]accumulator, error) {
	key, _ := fieldsKey(item, f.by)
	g := f.groups[key]
	if g == nil {
		g = make([]accumulator, len(f.fields))
		f.groups[key] = g
		if err := f.run.hold(groupCost*len(f.fields), len(key)); err != nil {
			return nil, err
		}
	}
	return g, nil
}

func (f *filler) learn(i int, item map[string]any) error {
	group, err := f.group(item)
	if err != nil {
		return err
	}
	for j, field := range f.fields {
		v, _ := lookup(item, field)
		if isEmpty(v) {
			continue
		}
		held, err := group[j].add(item, aggregation{op: f.op, field: field})
		if err != nil {
			return fmt.Errorf("item %d: %w", i, err)
		}
		if err := f.run.hold(held.values, held.text); err != nil {
			return err
		}
	}
	return nil
}

func fillItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	f := &filler{run: r, groups: map[string][]accumulator{}}
	if f.fields, err = r.names("fields"); err != nil {
		return nil, err
	}
	if f.by, err = r.names("groupBy"); err != nil {
		return nil, err
	}
	method, err := r.choice("method", fillValue, fillPrevious, fillMean)
	if err != nil {
		return nil, err
	}
	value, err := r.value("value")
	if err != nil {
		return nil, err
	}
	if len(f.fields) == 0 || (method == fillValue) == (value == nil) {
		return nil, fmt.Errorf("%w: set fields, and value only with method value", ErrInput)
	}
	switch method {
	case fillPrevious:
		f.op = opLast
	case fillMean:
		f.op = opAvg
		if err := items.eachObject(f.learn); err != nil {
			return nil, err
		}
	}
	cost, filled := sizeOf(value), 0
	out, err := r.emit(func(add func(any) error) error {
		return items.eachObject(func(i int, item map[string]any) error {
			var group []accumulator
			if method != fillValue {
				if group, err = f.group(item); err != nil {
					return err
				}
			}
			for j, field := range f.fields {
				if current, _ := lookup(item, field); !isEmpty(current) {
					continue
				}
				v := value
				if group != nil {
					if v, err = group[j].result(f.op); err != nil {
						return err
					}
				}
				if err := r.budget.spend(cost.values, cost.text); err != nil {
					return err
				}
				if !setField(item, field, v) {
					return fmt.Errorf("%w: item %d: cannot write %s", ErrInput, i, field)
				}
				if v != nil {
					filled++
				}
			}
			if method == fillPrevious {
				if err := f.learn(i, item); err != nil {
					return err
				}
			}
			return add(item)
		})
	})
	if err != nil {
		return nil, err
	}
	out["filled"] = filled
	return out, nil
}

func sampleMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		param("size", typeInt, "How many items to take. They keep their order", defaultSample),
		param("seed", typeInt, "Another number gives another sample. The same one always gives the same sample", 1),
	}, nil)
}

func sampleItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	size, err := r.whole("size", defaultSample, 0)
	if err != nil {
		return nil, err
	}
	seed, err := r.whole("seed", 1, 0)
	if err != nil {
		return nil, err
	}
	random := rand.New(rand.NewPCG(uint64(seed), 0)) // #nosec G404 G115 -- a sample, not a secret; seed is not negative
	left := items.count()
	return r.emit(func(add func(any) error) error {
		return items.each(func(_ int, item any) error {
			if size == 0 {
				return errStop
			}
			// Each item is taken with the chance that makes every sample of this size equally likely.
			take := left <= size || random.IntN(left) < size
			left--
			if !take {
				return nil
			}
			size--
			return add(item)
		})
	})
}

func sliceMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		param("offset", typeInt, "How many items to leave out at the start", 0),
		param("limit", typeInt, "How many items to return after that. Default: all", nil),
	}, nil)
}

func sliceItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	offset, err := r.whole("offset", 0, 0)
	if err != nil {
		return nil, err
	}
	limit, err := r.whole("limit", items.count(), 0)
	if err != nil {
		return nil, err
	}
	return r.emit(func(add func(any) error) error {
		return items.each(func(i int, item any) error {
			if i < offset {
				return nil
			}
			if i-offset >= limit {
				return errStop
			}
			return add(item)
		})
	})
}

const (
	winRowNumber     = "rowNumber"
	winPrevious      = "previous"
	winChange        = "change"
	winPercentChange = "percentChange"
	winCumulativeSum = "cumulativeSum"
	winMovingSum     = "movingSum"
	winMovingAvg     = "movingAvg"
	winMovingMin     = "movingMin"
	winMovingMax     = "movingMax"

	maxWindow = 10_000
)

func windowMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		param("groupBy", "[]string", "Fields that form the groups. Each group starts again. Default: one group with every item", nil),
		required("values", typeList, "What to add to each item, in the order the items come (use sort first): a list of {op, field, size, as}. "+
			"op is rowNumber, previous, change, percentChange, cumulativeSum, movingSum, movingAvg, movingMin or movingMax. "+
			"size is how many items back previous, change and percentChange look (default 1), or how many items a moving op covers, with the current one. "+
			"as is the name of the result, by default op_field"),
	}, nil)
}

type window struct {
	op, field, as string
	size          int
	moving        bool
}

// windowState is one window in one group.
type windowState struct {
	count int
	sum   *big.Rat
	// last holds the latest values in a ring. next is where the oldest one is.
	last []any
	next int
}

func (r *run) windows() ([]window, error) {
	specs, err := r.objects("values")
	if err != nil {
		return nil, err
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("%w: values needs at least one {op, field}", ErrInput)
	}
	out := make([]window, len(specs))
	for i, spec := range specs {
		if out[i], err = newWindow(spec); err != nil {
			return nil, fmt.Errorf("values[%d]: %w", i, err)
		}
		for _, other := range out[:i] {
			if other.as == out[i].as {
				return nil, fmt.Errorf("%w: values[%d]: the name %s is already used: set as", ErrInput, i, other.as)
			}
		}
	}
	return out, nil
}

func newWindow(spec map[string]any) (window, error) {
	w := window{size: 1}
	w.op, _ = spec["op"].(string)
	w.field, _ = spec["field"].(string)
	w.as, _ = spec["as"].(string)
	switch w.op {
	case winRowNumber, winPrevious, winChange, winPercentChange, winCumulativeSum:
	case winMovingSum, winMovingAvg, winMovingMin, winMovingMax:
		w.moving = true
	default:
		return w, fmt.Errorf("%w: unknown op %q", ErrInput, w.op)
	}
	if w.field == "" && w.op != winRowNumber {
		return w, fmt.Errorf("%w: %s needs a field", ErrInput, w.op)
	}
	if size := spec["size"]; size != nil || w.moving {
		n, ok := asWhole(size)
		if !ok || n < 1 || n > maxWindow {
			return w, fmt.Errorf("%w: size must be a whole number from 1 to %d", ErrInput, maxWindow)
		}
		w.size = n
	}
	if w.as == "" {
		w.as = w.op
		if w.field != "" {
			w.as += "_" + lastSegment(w.field)
		}
	}
	return w, nil
}

func windowItems(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	by, err := r.names("groupBy")
	if err != nil {
		return nil, err
	}
	windows, err := r.windows()
	if err != nil {
		return nil, err
	}
	groups := map[string][]windowState{}
	return r.emit(func(add func(any) error) error {
		return items.eachObject(func(i int, item map[string]any) error {
			key, _ := fieldsKey(item, by)
			states := groups[key]
			if states == nil {
				states = make([]windowState, len(windows))
				groups[key] = states
				held := groupCost * len(windows)
				for _, w := range windows {
					held += (w.size + 1) / 2
				}
				if err := r.hold(held, len(key)); err != nil {
					return fmt.Errorf("%d groups: %w", len(groups), err)
				}
			}
			if err := r.budget.spend(len(windows), 0); err != nil {
				return err
			}
			out := copyOf(item)
			for j, w := range windows {
				if _, exists := item[w.as]; exists {
					return fmt.Errorf("%w: item %d already has a field %s: set as", ErrInput, i, w.as)
				}
				v, held, err := states[j].advance(w, item)
				if err != nil {
					return fmt.Errorf("item %d: %w", i, err)
				}
				if err := r.hold(held.values, held.text); err != nil {
					return err
				}
				out[w.as] = v
			}
			return add(out)
		})
	})
}

// advance takes the next item of the group and returns the value of the window for it, with how much
// more text the group now holds.
func (s *windowState) advance(w window, item map[string]any) (any, size, error) {
	s.count++
	if w.op == winRowNumber {
		return s.count, size{}, nil
	}
	v, _ := lookup(item, w.field)
	if w.op == winPrevious {
		old := s.push(v, w.size)
		return old, size{text: sizeOf(v).text - sizeOf(old).text}, nil
	}
	var n *big.Rat
	if v != nil {
		var ok bool
		if n, ok = exact(v); !ok {
			return nil, size{}, fmt.Errorf("%s %w (got %s)", w.field, errNotNumber, typeName(v))
		}
	}
	out, err := s.number(w, v, n)
	return out, size{}, err
}

func (s *windowState) push(v any, size int) (oldest any) {
	if s.last == nil {
		s.last = make([]any, size)
	}
	oldest, s.last[s.next] = s.last[s.next], v
	s.next = (s.next + 1) % size
	return oldest
}

func (s *windowState) number(w window, v any, n *big.Rat) (any, error) {
	if s.sum == nil {
		s.sum = new(big.Rat)
	}
	if n != nil {
		s.sum.Add(s.sum, n)
	}
	if w.op == winCumulativeSum {
		return number(s.sum)
	}
	oldest := s.push(v, w.size)
	before, hasBefore := exact(oldest)
	switch w.op {
	case winChange, winPercentChange:
		if !hasBefore || n == nil {
			return nil, nil
		}
		change := new(big.Rat).Sub(n, before)
		if w.op == winPercentChange {
			if before.Sign() == 0 {
				return nil, nil
			}
			change.Quo(change, before.Abs(before))
			change.Mul(change, big.NewRat(100, 1))
		}
		return number(change)
	}
	if hasBefore {
		s.sum.Sub(s.sum, before)
	}
	if s.count < w.size {
		return nil, nil // the window is not full yet
	}
	return s.moving(w.op)
}

// moving computes a full window. Null values in it are left out.
func (s *windowState) moving(op string) (any, error) {
	if op == winMovingSum {
		return number(s.sum)
	}
	count := 0
	var extreme any
	for _, v := range s.last {
		if v == nil {
			continue
		}
		count++
		c := compareNumbers(v, extreme)
		if extreme == nil || (op == winMovingMin && c < 0) || (op == winMovingMax && c > 0) {
			extreme = v
		}
	}
	if op != winMovingAvg || count == 0 {
		return extreme, nil
	}
	return number(new(big.Rat).Quo(s.sum, big.NewRat(int64(count), 1)))
}
