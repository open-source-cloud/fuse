package data

import (
	"fmt"
	"math"
	"slices"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	scaleDifference = "difference"
	scaleRatio      = "ratio"

	// lowestHistory is the fewest values that can say what is normal.
	lowestHistory = 4
	// maxReportedGroups caps the groups listed as too small to judge.
	maxReportedGroups = 100

	// These make the two measures of spread equal to a standard deviation when values follow a bell curve.
	medianSpread = 1.4826
	meanSpread   = 1.2533
)

func anomaliesMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		required("fields", "[]string", "Fields with the numbers to check, e.g. total, taxRate"),
		param("groupBy", "[]string", "Compare each item only with items that have the same values here, e.g. supplier or category", nil),
		param("scale", typeString, "difference (default) looks at how far a value is from the typical one. ratio looks at how many times larger or smaller it is, which suits prices and spending. It needs values above 0", scaleDifference).OneOf(scaleDifference, scaleRatio),
		param("limit", "float64", "How unusual a value must be. Lower finds more, higher finds less", 3.5),
		param("minChange", "float64", "Leave out values within this percentage of the typical one, e.g. 5", 0),
		param("minHistory", typeInt, "How many values a group needs before its items are judged, at least 4", 8),
		param("date", typeString, "With since: field with the date of the item", nil),
		param("since", typeString, "Only check items from this date on, as YYYY-MM-DD, and compare them with the earlier ones", nil),
		param("as", typeString, "Field that receives what was found", "anomalies"),
	}, []workflow.ParameterSchema{
		param("checked", typeInt, "Number of values compared", nil),
		param("missing", typeInt, "Number of values that are missing", nil),
		param("notJudged", typeInt, "Number of values in groups with too little history to say what is normal", nil),
		param("smallGroups", typeList, "The first 100 of those groups, as {group, field, history}", nil),
	})
}

// normal is what is usual for one field in one group.
type normal struct {
	group   any
	history []float64
	typical float64
	spread  float64
	low     float64
	high    float64
	unknown int // values that could not be judged
}

type anomalyFinder struct {
	run              *run
	fields, groupBy  []string
	ratio            bool
	limit, minChange float64
	minHistory       int
	date, as         string
	since            day
	split            bool
	groups           []map[string]*normal // by field
	order            [][]*normal
	checked, missing int
	numbers          int
}

func anomalies(r *run) (map[string]any, error) {
	f, err := newAnomalyFinder(r)
	if err != nil {
		return nil, err
	}
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	if err := items.each(f.learn); err != nil {
		return nil, err
	}
	for _, groups := range f.order {
		for _, n := range groups {
			f.settle(n)
		}
	}
	out, err := r.emit(func(add func(any) error) error {
		return items.eachObject(func(i int, item map[string]any) error {
			found, err := f.check(item)
			if err != nil {
				return fmt.Errorf("item %d: %w", i, err)
			}
			if len(found) == 0 {
				return nil
			}
			if _, exists := item[f.as]; exists {
				return fmt.Errorf("%w: item %d already has a field %s: set as", ErrInput, i, f.as)
			}
			item = copyOf(item)
			item[f.as] = found
			return add(item)
		})
	})
	if err != nil {
		return nil, err
	}
	out["checked"], out["missing"] = f.checked, f.missing
	out["smallGroups"], out["notJudged"] = f.small()
	return out, nil
}

func newAnomalyFinder(r *run) (*anomalyFinder, error) {
	f := &anomalyFinder{run: r}
	var err error
	if f.fields, err = r.statFields("fields", 1); err != nil {
		return nil, err
	}
	if f.groupBy, err = r.names("groupBy"); err != nil {
		return nil, err
	}
	scale, err := r.choice("scale", scaleDifference, scaleRatio)
	if err != nil {
		return nil, err
	}
	f.ratio = scale == scaleRatio
	if f.limit, err = r.number("limit", 3.5, 0.1); err != nil {
		return nil, err
	}
	if f.minChange, err = r.number("minChange", 0, 0); err != nil {
		return nil, err
	}
	if f.minHistory, err = r.whole("minHistory", 8, lowestHistory); err != nil {
		return nil, err
	}
	if f.as, err = r.textOr("as", "anomalies"); err != nil {
		return nil, err
	}
	if f.date, err = r.text("date"); err != nil {
		return nil, err
	}
	if f.since, f.split, err = r.dayInput("since"); err != nil {
		return nil, err
	}
	if f.split != (f.date != "") {
		return nil, fmt.Errorf("%w: set date and since together", ErrInput)
	}
	f.order = make([][]*normal, len(f.fields))
	for range f.fields {
		f.groups = append(f.groups, map[string]*normal{})
	}
	return f, nil
}

// isNew says whether an item is checked, when since splits the items in two.
func (f *anomalyFinder) isNew(item any) (bool, error) {
	if !f.split {
		return true, nil
	}
	d, found, err := dayAt(item, f.date)
	if err == nil && !found {
		err = fmt.Errorf("%w: %s has no date", ErrInput, f.date)
	}
	return d >= f.since, err
}

func (f *anomalyFinder) value(item any, field string) (v float64, found bool, err error) {
	v, found, err = numberAt(item, field)
	if err != nil || !found || !f.ratio {
		return v, found, err
	}
	if v <= 0 {
		return 0, false, fmt.Errorf("%w: %s is %v, and scale ratio needs values above 0", ErrInput, field, v)
	}
	return math.Log(v), true, nil
}

// learn adds the values of one item to what its groups know.
func (f *anomalyFinder) learn(i int, item any) error {
	isNew, err := f.isNew(item)
	if err != nil {
		return fmt.Errorf("item %d: %w", i, err)
	}
	key, _ := fieldsKey(item, f.groupBy)
	for at, field := range f.fields {
		v, found, err := f.value(item, field)
		if err != nil {
			return fmt.Errorf("item %d: %w", i, err)
		}
		if !found {
			continue
		}
		n := f.groups[at][key]
		if n == nil {
			if n, err = f.newGroup(item, len(key)); err != nil {
				return err
			}
			f.groups[at][key] = n
			f.order[at] = append(f.order[at], n)
		}
		if f.split && isNew {
			continue
		}
		if f.numbers++; f.numbers > maxNumbers {
			return errTooManyNumbers()
		}
		n.history = append(n.history, v)
	}
	return nil
}

func (f *anomalyFinder) newGroup(item any, size int) (*normal, error) {
	group := make(map[string]any, len(f.groupBy))
	for _, name := range f.groupBy {
		group[name], _ = lookup(item, name)
	}
	return &normal{group: group}, f.run.hold(10+2*len(f.groupBy), size)
}

// settle works out what is normal. It uses medians, because a mean and a standard deviation are
// themselves moved by the values we are looking for.
func (f *anomalyFinder) settle(n *normal) {
	if len(n.history) < f.minHistory {
		return
	}
	slices.Sort(n.history)
	n.typical = quantile(n.history, 0.5)
	away, sum := make([]float64, len(n.history)), 0.0
	for i, v := range n.history {
		away[i] = math.Abs(v - n.typical)
		sum += away[i]
	}
	slices.Sort(away)
	n.spread = medianSpread * quantile(away, 0.5)
	if n.spread <= rounding(n.typical) {
		// More than half of the values are the same, such as a tax rate.
		n.spread = meanSpread * sum / float64(len(away))
	}
	reach := max(f.limit*n.spread, rounding(n.typical))
	n.low, n.high = n.typical-reach, n.typical+reach
}

// check returns what is unusual in one item, the most unusual field first.
func (f *anomalyFinder) check(item map[string]any) ([]any, error) {
	isNew, err := f.isNew(item)
	if err != nil || !isNew {
		return nil, err
	}
	key, _ := fieldsKey(item, f.groupBy)
	type finding struct {
		score float64
		row   map[string]any
	}
	var found []finding
	for at, field := range f.fields {
		v, exists, err := f.value(item, field)
		if err != nil {
			return nil, err
		}
		if !exists {
			f.missing++
			continue
		}
		n := f.groups[at][key]
		if len(n.history) < f.minHistory {
			n.unknown++
			continue
		}
		f.checked++
		if v >= n.low && v <= n.high {
			continue
		}
		if row, score := f.finding(field, v, n); row != nil {
			found = append(found, finding{score, row})
		}
	}
	slices.SortStableFunc(found, func(a, b finding) int { return -compareFloats(a.score, b.score) })
	rows := make([]any, len(found))
	for i, one := range found {
		rows[i] = one.row
	}
	return rows, nil
}

func compareFloats(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// finding describes one unusual value in the numbers of the field itself.
func (f *anomalyFinder) finding(field string, v float64, n *normal) (row map[string]any, score float64) {
	plain := func(x float64) float64 { return x }
	if f.ratio {
		plain = math.Exp
	}
	value, typical := plain(v), plain(n.typical)
	change := math.NaN()
	if typical != 0 {
		change = 100 * (value - typical) / math.Abs(typical)
	}
	if math.Abs(change) < f.minChange {
		return nil, 0
	}
	direction, sign, limit := "high", "more", plain(n.high)
	if v < n.typical {
		direction, sign, limit = "low", "less", plain(n.low)
	}
	// Without any spread every other value is infinitely unusual, so there is no score to give.
	score = math.Inf(1)
	if n.spread > 0 {
		score = math.Abs(v-n.typical) / n.spread
	}
	return map[string]any{
		"field": field, "value": tidy(value), "typical": tidy(typical), "direction": direction,
		"low": tidy(plain(n.low)), "high": tidy(plain(n.high)), "changePercent": tidy(change), "score": tidy(score),
		"history": len(n.history),
		"reason": fmt.Sprintf("%s is %s, %s than the limit of %s. The typical value is %s, from %d values",
			field, short(value), sign, short(limit), short(typical), len(n.history)),
	}, score
}

// short writes a number for a person: two decimals, or more when it is small.
func short(f float64) string {
	if f != 0 && math.Abs(f) < 1 {
		return fmt.Sprintf("%.4g", f)
	}
	return textOf(math.Round(f*100) / 100)
}

func (f *anomalyFinder) small() (groups []any, values int) {
	groups = []any{}
	for at, field := range f.fields {
		for _, n := range f.order[at] {
			if n.unknown == 0 {
				continue
			}
			values += n.unknown
			if len(groups) < maxReportedGroups {
				groups = append(groups, map[string]any{"group": n.group, "field": field, "history": len(n.history)})
			}
		}
	}
	return groups, values
}
