package data

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"gonum.org/v1/gonum/stat/distuv"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	everyMonth = "month"
	everyWeek  = "week"
	everyDay   = "day"

	forecastSum   = "sum"
	forecastCount = "count"
	forecastAvg   = "avg"
	forecastLast  = "last"

	confidenceNone   = "none"
	confidenceLow    = "low"
	confidenceNormal = "normal"

	// lowestPeriods is the shortest history that gets a forecast.
	lowestPeriods = 6
	// maxPeriods is how much of a longer history is used, the latest part.
	maxPeriods = 1000
	maxAhead   = 366
	// maxSeries caps the groups forecast in one call.
	maxSeries = 1000
)

func forecastMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		required("date", typeString, "Field with the date of the item"),
		param("field", typeString, "Field with the numbers to forecast. Not needed with op count", nil),
		param("every", typeString, "Length of a period: month (default), week (from Monday) or day", everyMonth),
		param("op", typeString, "How the items of a period become one number: sum (default), count, avg, or last for balances", forecastSum),
		param("periods", typeInt, "How many periods to forecast", 3),
		param("groupBy", "[]string", "Make one forecast for each value of these fields, e.g. product", nil),
		param("level", typeInt, "How often the real number should fall between low and high, in percent: from 50 to 99", 80),
		param("until", typeString, "Last day with complete data, as YYYY-MM-DD. Later items and unfinished periods are left out. Without it, a last period that looks unfinished is left out", nil),
	}, []workflow.ParameterSchema{
		param("items", typeList, "The forecast, as the groupBy fields and {date, value, low, high}. date is the first day of the period. A series with too little history has no items", nil),
		countOutput,
		param("enough", typeBool, "False when the history of any series is too short for a forecast", nil),
		param("confidence", typeString, "The lowest confidence of all series: none, low or normal", nil),
		param("series", typeList, "For each series: group, enough, confidence, periods, from, to, method, typicalErrorPercent, simpleErrorPercent and warnings, as {code, text}", nil),
	})
}

// calendar turns days into periods that can be counted.
type calendar struct {
	every  string
	season int
}

var calendars = map[string]calendar{
	everyMonth: {everyMonth, 12}, everyWeek: {everyWeek, 52}, everyDay: {everyDay, 7},
}

func (c calendar) period(d day) int {
	switch c.every {
	case everyMonth:
		t := d.time()
		return t.Year()*12 + int(t.Month()) - 1
	case everyWeek:
		return int(math.Floor(float64(d+3) / 7)) // 1970-01-01 was a Thursday
	}
	return int(d)
}

func (c calendar) start(period int) day {
	switch c.every {
	case everyMonth:
		return dayOf(time.Date(period/12, time.Month(period%12+1), 1, 0, 0, 0, 0, time.UTC))
	case everyWeek:
		return day(period*7 - 3)
	}
	return day(period)
}

// bucket is what is known of one period.
type bucket struct {
	sum         float64
	count       int
	last        float64
	first, late day // days of the first and the last item
}

func (b *bucket) add(d day, n float64) {
	if b.count == 0 {
		b.first, b.late = d, d
	}
	b.first = min(b.first, d)
	if d >= b.late {
		b.late, b.last = d, n
	}
	b.sum += n
	b.count++
}

func (b *bucket) value(op string) float64 {
	switch op {
	case forecastCount:
		return float64(b.count)
	case forecastAvg:
		return b.sum / float64(b.count)
	case forecastLast:
		return b.last
	}
	return b.sum
}

type series struct {
	group    map[string]any
	buckets  map[int]*bucket
	from     int // first period of values
	values   []float64
	warnings []any
	// confidence is the answer to "can I rely on this?"
	confidence string
}

func (s *series) warn(code, text string, args ...any) {
	s.warnings = append(s.warnings, map[string]any{"code": code, "text": fmt.Sprintf(text, args...)})
}

type forecaster struct {
	run                 *run
	date, field, op     string
	calendar            calendar
	ahead               int
	level               float64
	groupBy             []string
	until               day
	hasUntil            bool
	series              map[string]*series
	all                 *series // every item, whatever its group
	end                 int     // last period with complete data
	unfinished          *bucket // the period after end, when it was left out
	order               []*series
	items, descriptions []any
}

func forecast(r *run) (map[string]any, error) {
	f, err := newForecaster(r)
	if err != nil {
		return nil, err
	}
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	if err := items.each(f.collect); err != nil {
		return nil, err
	}
	if len(f.order) == 0 {
		return nil, fmt.Errorf("%w: no item has both a date and a value", ErrInput)
	}
	f.findEnd()
	lowest := confidenceNormal
	for _, s := range f.order {
		if err := f.solve(s); err != nil {
			return nil, err
		}
		if s.confidence == confidenceNone || lowest == confidenceNormal {
			lowest = s.confidence
		}
	}
	return map[string]any{
		"items": f.items, "count": len(f.items), "series": f.descriptions,
		"enough": lowest != confidenceNone, "confidence": lowest,
	}, nil
}

func newForecaster(r *run) (*forecaster, error) {
	f := &forecaster{run: r, series: map[string]*series{}, all: &series{buckets: map[int]*bucket{}}, items: []any{}}
	every, err := r.choice("every", everyMonth, everyWeek, everyDay)
	if err != nil {
		return nil, err
	}
	f.calendar = calendars[every]
	if f.op, err = r.choice("op", forecastSum, forecastCount, forecastAvg, forecastLast); err != nil {
		return nil, err
	}
	if f.date, err = r.text("date"); err != nil {
		return nil, err
	}
	if f.field, err = r.text("field"); err != nil {
		return nil, err
	}
	if f.date == "" || (f.field == "" && f.op != forecastCount) {
		return nil, fmt.Errorf("%w: date and field are required", ErrInput)
	}
	if f.ahead, err = r.whole("periods", 3, 1); err != nil {
		return nil, err
	}
	level, err := r.whole("level", 80, 50)
	if err != nil {
		return nil, err
	}
	if f.ahead > maxAhead || level > 99 {
		return nil, fmt.Errorf("%w: periods must be at most %d and level at most 99", ErrInput, maxAhead)
	}
	f.level = float64(level) / 100
	if f.until, f.hasUntil, err = r.dayInput("until"); err != nil {
		return nil, err
	}
	if f.groupBy, err = r.names("groupBy"); err != nil {
		return nil, err
	}
	taken := []string{"date", "value", "low", "high"}
	for _, g := range f.groupBy {
		if slices.Contains(taken, lastSegment(g)) {
			return nil, fmt.Errorf("%w: groupBy cannot write a field %s: rename it with pick first", ErrInput, lastSegment(g))
		}
		taken = append(taken, lastSegment(g))
	}
	return f, nil
}

func (f *forecaster) collect(i int, item any) error {
	d, found, err := dayAt(item, f.date)
	n, hasNumber := 0.0, true
	if err == nil && f.op != forecastCount {
		n, hasNumber, err = numberAt(item, f.field)
	}
	if err != nil {
		return fmt.Errorf("item %d: %w", i, err)
	}
	if !found || !hasNumber || (f.hasUntil && d > f.until) {
		return nil
	}
	key, _ := fieldsKey(item, f.groupBy)
	s := f.series[key]
	if s == nil {
		if len(f.order) == maxSeries {
			return fmt.Errorf("%w: at most %d series in one call: use filter first", ErrInput, maxSeries)
		}
		s = &series{group: map[string]any{}, buckets: map[int]*bucket{}}
		for _, g := range f.groupBy {
			s.group[lastSegment(g)], _ = lookup(item, g)
		}
		f.series[key], f.order = s, append(f.order, s)
	}
	for _, one := range []*series{s, f.all} {
		period := f.calendar.period(d)
		b := one.buckets[period]
		if b == nil {
			if err := f.run.hold(8, 0); err != nil {
				return err
			}
			b = &bucket{}
			one.buckets[period] = b
		}
		b.add(d, n)
	}
	return nil
}

// solve forecasts one series and adds it to the output.
func (f *forecaster) solve(s *series) error {
	f.fillValues(s)
	about := map[string]any{"group": s.group, "enough": false, "periods": len(s.values)}
	if len(s.values) > 0 {
		about["from"] = f.calendar.start(s.from).String()
		about["to"] = (f.calendar.start(s.from+len(s.values)) - 1).String()
	}
	s.confidence = confidenceNone
	if n := len(s.values); n < max(lowestPeriods, 2*f.ahead) {
		s.warn("shortHistory", "%d %ss of history are not enough to forecast %d: at least %d are needed", n, f.calendar.every, f.ahead, max(lowestPeriods, 2*f.ahead))
	} else {
		stop := func() error {
			if f.run.ctx.Err() != nil {
				return f.run.timeoutError()
			}
			return nil
		}
		model, err := bestModel(s.values, f.calendar.season, stop)
		if err != nil {
			return err
		}
		past, err := replay(s.values, f.calendar.season, f.ahead, stop)
		if err != nil {
			return err
		}
		f.judge(s, past)
		about["enough"], about["method"] = true, model.name()
		about["typicalErrorPercent"], about["simpleErrorPercent"] = percentOf(past.missed, past.actual), percentOf(past.simple, past.actual)
		f.predict(s, model, past)
	}
	about["confidence"], about["warnings"] = s.confidence, append([]any{}, s.warnings...)
	f.descriptions = append(f.descriptions, about)
	return nil
}

func percentOf(part, whole float64) any {
	if whole == 0 {
		return nil
	}
	return tidy(100 * part / whole)
}

func (f *forecaster) predict(s *series, model *model, past past) {
	points := model.forecast(f.ahead)
	// The misses of the past also hold what the model does not know about itself.
	sigma := max(model.sigma, past.sigma)
	reach := distuv.StudentsT{Mu: 0, Sigma: 1, Nu: float64(model.freedom)}.Quantile(0.5 + f.level/2)
	lowest := math.Inf(-1)
	if slices.Min(s.values) >= 0 {
		lowest = 0 // what was never negative does not become so
	}
	for h, p := range points {
		margin := reach * sigma * model.growth(h+1)
		row := copyOf(s.group)
		row["date"] = f.calendar.start(s.from + len(s.values) + h).String()
		row["value"], row["low"], row["high"] = tidy(max(lowest, p)), tidy(max(lowest, p-margin)), tidy(max(lowest, p+margin))
		f.items = append(f.items, row)
	}
}

// judge says how far the forecast can be relied on, and why.
func (f *forecaster) judge(s *series, past past) {
	s.confidence = confidenceNormal
	n, season := len(s.values), f.calendar.season
	if n < 2*season {
		s.confidence = confidenceLow
		s.warn("noSeason", "%d %ss of history do not show what repeats every %d: at least %d are needed", n, f.calendar.every, season, 2*season)
	}
	if past.actual > 0 && past.missed > past.simple {
		s.confidence = confidenceLow
		s.warn("notBetterThanSimple", "on past %ss this did worse than repeating an earlier number", f.calendar.every)
	}
	if past.actual > 0 && past.missed > 0.5*past.actual {
		s.confidence = confidenceLow
		s.warn("largeError", "on past %ss it missed by %s%%", f.calendar.every, short(100*past.missed/past.actual))
	}
}

// findEnd sets the last period with complete data. It is the same for every series: a product that
// stopped selling has zeros since then, and not a history that ends earlier.
func (f *forecaster) findEnd() {
	periods := f.all.periods()
	f.end = periods[len(periods)-1]
	if f.hasUntil {
		f.end = f.calendar.period(f.until+1) - 1
		return
	}
	// The last period is unfinished when its items stop earlier than those of any other period did.
	unused := func(p int) day { return f.calendar.start(p+1) - f.all.buckets[p].late }
	if f.total() && stands(f.end, periods[:len(periods)-1], unused) {
		f.unfinished = f.all.buckets[f.end]
		f.end--
	}
}

// total says whether a period without items is a 0, and an unfinished one is too low.
func (f *forecaster) total() bool { return f.op == forecastSum || f.op == forecastCount }

func (s *series) periods() []int {
	out := make([]int, 0, len(s.buckets))
	for p := range s.buckets {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// fillValues turns the periods of a series into a list without gaps.
func (f *forecaster) fillValues(s *series) {
	periods := s.periods()
	from, to, total := periods[0], f.end, f.total()
	if f.unfinished != nil {
		s.warn("unfinishedPeriod", "the %s of %s was left out, because its last item is from %s: set until if it is complete", f.calendar.every, f.calendar.start(to+1), f.unfinished.late)
	}
	if total && f.startsLate(s, periods) {
		s.warn("unfinishedPeriod", "the %s of %s was left out, because its first item is from %s", f.calendar.every, f.calendar.start(from), s.buckets[from].first)
		from++
	}
	from = max(from, to-maxPeriods+1)
	s.from = from
	empty, value := 0, 0.0
	for p := from; p <= to; p++ {
		if b := s.buckets[p]; b != nil {
			value = b.value(f.op)
		} else {
			empty++
			if total {
				value = 0
			}
		}
		s.values = append(s.values, value)
	}
	if empty > 0 {
		meaning := "count as 0"
		if !total {
			meaning = "repeat the one before"
		}
		s.warn("emptyPeriods", "%d of %d %ss have no items and %s", empty, len(s.values), f.calendar.every, meaning)
	}
}

// startsLate says whether the items of the first period begin later than those of any other period did.
func (f *forecaster) startsLate(s *series, periods []int) bool {
	unused := func(p int) day { return s.buckets[p].first - f.calendar.start(p) }
	return stands(periods[0], periods[1:], unused)
}

// stands says whether more days of p are unused than of any other period.
func stands(p int, others []int, unused func(int) day) bool {
	if len(others) < 2 {
		return false
	}
	most := slices.MaxFunc(others, func(a, b int) int { return cmp.Compare(unused(a), unused(b)) })
	return unused(p) > unused(most)
}

// past is how forecasts made at earlier moments compare with what happened next.
type past struct {
	actual, missed, simple float64 // sums of sizes
	sigma                  float64 // of the first period ahead
}

// replay makes the forecast again at up to 8 earlier moments, each time with only what was known then.
func replay(values []float64, season, ahead int, stop func() error) (past, error) {
	var p past
	n := len(values)
	squares, times := 0.0, 0
	for origin := max(lowestPeriods, n/2, n-8-ahead+1); origin < n; origin++ {
		known := values[:origin]
		model, err := bestModel(known, season, stop)
		if err != nil {
			return p, err
		}
		for h, guess := range model.forecast(min(ahead, n-origin)) {
			actual := values[origin+h]
			simple := known[origin-1]
			if origin >= 2*season {
				simple = known[origin-season+h%season]
			}
			p.actual += math.Abs(actual)
			p.missed += math.Abs(actual - guess)
			p.simple += math.Abs(actual - simple)
			if h == 0 {
				squares += (actual - guess) * (actual - guess)
				times++
			}
		}
	}
	if times >= 3 {
		p.sigma = math.Sqrt(squares / float64(times))
	}
	return p, nil
}

var errNoModel = errors.New("no model fits the history")
