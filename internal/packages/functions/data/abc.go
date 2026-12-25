package data

import (
	"fmt"
	"slices"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	classA = "A"
	classB = "B"
	classC = "C"
)

func abcMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		required("groupBy", "[]string", "What to rank, e.g. product, customer or supplier"),
		required("field", typeString, "Field with the numbers to add up, e.g. total"),
		param("a", "float64", "Class A is the largest ones that together make this percentage of the total", 80),
		param("b", "float64", "Class B goes on up to this percentage. The rest is class C", 95),
	}, []workflow.ParameterSchema{
		param("total", "float64", "Sum of the totals above 0, which the shares are a part of", nil),
		param("classes", typeList, "For each class: class, count, countPercent, total and sharePercent", nil),
	})
}

// ranked is a total and where it stands among the others.
type ranked struct {
	group  map[string]any
	total  float64
	share  float64 // percent
	upTo   float64 // percent, with every larger one
	class  string
	number int // rank, from 1
}

// classify sorts by total, the largest first, and splits at the limits.
func classify(rows []*ranked, a, b float64) (whole float64) {
	slices.SortStableFunc(rows, func(x, y *ranked) int { return -compareFloats(x.total, y.total) })
	for _, row := range rows {
		whole += max(0, row.total)
	}
	sum := 0.0
	for i, row := range rows {
		row.number, row.class = i+1, classC
		// The one that crosses the limit still belongs to the class: a single huge customer is an A.
		if row.total > 0 {
			switch before := 100 * sum / whole; {
			case before < a-1e-9:
				row.class = classA
			case before < b-1e-9:
				row.class = classB
			}
			sum += row.total
			row.share = 100 * row.total / whole
		}
		if whole > 0 {
			row.upTo = 100 * sum / whole
		}
	}
	return whole
}

func (r *run) classLimits() (a, b float64, err error) {
	if a, err = r.number("a", 80, 0); err != nil {
		return 0, 0, err
	}
	if b, err = r.number("b", 95, 0); err != nil {
		return 0, 0, err
	}
	if a <= 0 || a >= b || b > 100 {
		return 0, 0, fmt.Errorf("%w: a must be above 0 and below b, and b at most 100", ErrInput)
	}
	return a, b, nil
}

// groupFields reads groupBy and refuses names that would hide a field of the output.
func (r *run) groupFields(taken ...string) ([]string, error) {
	fields, err := r.names("groupBy")
	if err != nil {
		return nil, err
	}
	for _, g := range fields {
		if slices.Contains(taken, lastSegment(g)) {
			return nil, fmt.Errorf("%w: groupBy cannot write a field %s: rename it with pick first", ErrInput, lastSegment(g))
		}
		taken = append(taken, lastSegment(g))
	}
	return fields, nil
}

func groupOf(item any, fields []string) map[string]any {
	group := make(map[string]any, len(fields))
	for _, g := range fields {
		group[lastSegment(g)], _ = lookup(item, g)
	}
	return group
}

func abcCurve(r *run) (map[string]any, error) {
	by, err := r.groupFields("rank", "total", "sharePercent", "cumulativePercent", "class")
	if err != nil {
		return nil, err
	}
	field, err := r.text("field")
	if err != nil {
		return nil, err
	}
	if len(by) == 0 || field == "" {
		return nil, fmt.Errorf("%w: groupBy and field are required", ErrInput)
	}
	a, b, err := r.classLimits()
	if err != nil {
		return nil, err
	}
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	groups, rows := map[string]*ranked{}, []*ranked{}
	err = items.each(func(i int, item any) error {
		n, _, err := numberAt(item, field)
		if err != nil {
			return fmt.Errorf("item %d: %w", i, err)
		}
		key, _ := fieldsKey(item, by)
		row := groups[key]
		if row == nil {
			if err := r.hold(8+2*len(by), 2*len(key)); err != nil {
				return err
			}
			row = &ranked{group: groupOf(item, by)}
			groups[key], rows = row, append(rows, row)
		}
		row.total += n
		return nil
	})
	if err != nil {
		return nil, err
	}
	whole := classify(rows, a, b)
	out, err := r.emit(func(add func(any) error) error {
		for _, row := range rows {
			item := copyOf(row.group)
			item["rank"], item["total"], item["class"] = row.number, tidy(row.total), row.class
			item["sharePercent"], item["cumulativePercent"] = tidy(row.share), tidy(row.upTo)
			if err := add(item); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out["total"], out["classes"] = tidy(whole), classTotals(rows)
	return out, nil
}

func classTotals(rows []*ranked) []any {
	out := make([]any, 0, 3)
	for _, class := range []string{classA, classB, classC} {
		count, total, share := 0, 0.0, 0.0
		for _, row := range rows {
			if row.class == class {
				count, total, share = count+1, total+row.total, share+row.share
			}
		}
		out = append(out, map[string]any{
			"class": class, "count": count, "countPercent": percentOf(float64(count), float64(len(rows))),
			"total": tidy(total), "sharePercent": tidy(share),
		})
	}
	return out
}
