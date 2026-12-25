package data

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	activityNew     = "new"
	activityActive  = "active"
	activitySlowing = "slowing"
	activityLost    = "lost"
	activityUnknown = "unknown"

	// typicalWeight is how many gaps of its own a customer needs to count as much as the others do.
	typicalWeight = 2
)

func segmentsMetadata() workflow.FunctionMetadata {
	return largeMetadata([]workflow.ParameterSchema{
		required("customer", typeString, "Field that says who bought, e.g. customerId"),
		required("date", typeString, "Field with the date of the purchase"),
		required("amount", typeString, "Field with the amount of the purchase. Refunds are below 0"),
		param("until", typeString, "The day to look back from, as YYYY-MM-DD. Default: the last date in the items", nil),
		param("slowingAfter", "float64", "A customer is slowing after this many times the usual time between purchases", 2),
		param("lostAfter", "float64", "A customer is lost after this many times the usual time between purchases", 4),
		param("a", "float64", "Value A is the largest customers that together make this percentage of the total", 80),
		param("b", "float64", "Value B goes on up to this percentage. The rest is value C", 95),
	}, []workflow.ParameterSchema{
		param("segments", typeList, "For each segment found: activity, value, count, total and sharePercent", nil),
		param("typicalDays", "float64", "The usual days between two purchases of a customer. Null when nobody bought twice", nil),
		param("until", typeString, "The day looked back from", nil),
		param("left", typeInt, "Customers left out because they have only refunds", nil),
	})
}

// buyer is what is known of one customer.
type buyer struct {
	ranked
	id          any
	days        map[day]struct{} // two purchases on one day are one visit
	first, last day
	usual       float64
	activity    string
}

// gap is the mean number of days between visits, when there are at least two.
func (b *buyer) gap() float64 { return float64(b.last-b.first) / float64(len(b.days)-1) }

type segmenter struct {
	run                    *run
	customer, date, amount string
	until                  day
	hasUntil               bool
	slowing, lost, a, b    float64
	found                  map[string]*buyer
	buyers                 []*buyer
	left                   int
}

func newSegmenter(r *run) (*segmenter, error) {
	s := &segmenter{run: r, found: map[string]*buyer{}}
	var err error
	for name, field := range map[string]*string{"customer": &s.customer, "date": &s.date, "amount": &s.amount} {
		if *field, err = r.text(name); err != nil {
			return nil, err
		}
		if *field == "" {
			return nil, fmt.Errorf("%w: %s is required", ErrInput, name)
		}
	}
	if s.until, s.hasUntil, err = r.dayInput("until"); err != nil {
		return nil, err
	}
	if s.slowing, err = r.number("slowingAfter", 2, 1); err != nil {
		return nil, err
	}
	if s.lost, err = r.number("lostAfter", 4, 1); err != nil {
		return nil, err
	}
	if s.lost <= s.slowing {
		return nil, fmt.Errorf("%w: lostAfter must be above slowingAfter", ErrInput)
	}
	s.a, s.b, err = r.classLimits()
	return s, err
}

func (s *segmenter) collect(i int, item any) error {
	id, _ := lookup(item, s.customer)
	d, hasDay, err := dayAt(item, s.date)
	if err != nil {
		return fmt.Errorf("item %d: %w", i, err)
	}
	n, hasAmount, err := numberAt(item, s.amount)
	if err != nil {
		return fmt.Errorf("item %d: %w", i, err)
	}
	if isEmpty(id) || !hasDay || !hasAmount || (s.hasUntil && d > s.until) {
		return nil
	}
	key := keyOf(id)
	b := s.found[key]
	if b == nil {
		if err := s.run.hold(12, 2*len(key)); err != nil {
			return err
		}
		b = &buyer{id: id, days: map[day]struct{}{}}
		s.found[key], s.buyers = b, append(s.buyers, b)
	}
	b.total += n
	if n <= 0 {
		return nil // a refund is not a visit
	}
	if len(b.days) == 0 {
		b.first, b.last = d, d
	}
	b.first, b.last = min(b.first, d), max(b.last, d)
	if _, seen := b.days[d]; !seen {
		b.days[d] = struct{}{}
		return s.run.hold(1, 0)
	}
	return nil
}

func segments(r *run) (map[string]any, error) {
	s, err := newSegmenter(r)
	if err != nil {
		return nil, err
	}
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	if err := items.each(s.collect); err != nil {
		return nil, err
	}
	all := len(s.buyers)
	s.buyers = slices.DeleteFunc(s.buyers, func(b *buyer) bool { return len(b.days) == 0 })
	s.left = all - len(s.buyers)
	if len(s.buyers) == 0 {
		return nil, fmt.Errorf("%w: no item has a customer, a date and an amount above 0", ErrInput)
	}
	typical := s.judge()
	ranks := make([]*ranked, len(s.buyers))
	for i, b := range s.buyers {
		ranks[i] = &b.ranked
	}
	classify(ranks, s.a, s.b)
	slices.SortStableFunc(s.buyers, func(a, b *buyer) int { return cmp.Compare(a.number, b.number) })
	out, err := r.emit(func(add func(any) error) error {
		for _, b := range s.buyers {
			if err := add(s.row(b)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out["segments"], out["typicalDays"], out["until"], out["left"] = s.summary(), tidy(typical), s.until.String(), s.left
	return out, nil
}

// judge compares how long ago each customer bought with how often that customer does.
func (s *segmenter) judge() (typical float64) {
	gaps := []float64{}
	for _, b := range s.buyers {
		if !s.hasUntil {
			s.until = max(s.until, b.last)
		}
		if len(b.days) > 1 {
			gaps = append(gaps, b.gap())
		}
	}
	slices.Sort(gaps)
	typical = quantile(gaps, 0.5)
	for _, b := range s.buyers {
		b.usual = typical
		if n := float64(len(b.days) - 1); n > 0 {
			// Two or three visits say little about a customer, so the others count too.
			b.usual = (b.gap()*n + typical*typicalWeight) / (n + typicalWeight)
		}
		away := float64(s.until - b.last)
		switch {
		case math.IsNaN(typical):
			b.activity = activityUnknown
		case away > s.lost*b.usual:
			b.activity = activityLost
		case away > s.slowing*b.usual:
			b.activity = activitySlowing
		case len(b.days) <= 2 && float64(s.until-b.first) <= s.slowing*typical:
			b.activity = activityNew
		default:
			b.activity = activityActive
		}
	}
	return typical
}

func (s *segmenter) row(b *buyer) map[string]any {
	return map[string]any{
		"customer": b.id, "activity": b.activity, "value": b.class, "total": tidy(b.total), "sharePercent": tidy(b.share),
		"visits": len(b.days), "firstDate": b.first.String(), "lastDate": b.last.String(),
		"daysSinceLast": int(s.until - b.last), "usualDays": tidy(b.usual),
	}
}

func (s *segmenter) summary() []any {
	out := []any{}
	for _, activity := range []string{activityActive, activityNew, activitySlowing, activityLost, activityUnknown} {
		for _, class := range []string{classA, classB, classC} {
			count, total, share := 0, 0.0, 0.0
			for _, b := range s.buyers {
				if b.activity == activity && b.class == class {
					count, total, share = count+1, total+b.total, share+b.share
				}
			}
			if count > 0 {
				out = append(out, map[string]any{"activity": activity, "value": class, "count": count, "total": tidy(total), "sharePercent": tidy(share)})
			}
		}
	}
	return out
}
