package data

import (
	"fmt"
	"math"

	"gonum.org/v1/gonum/stat/distuv"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	verdictBetter  = "better"
	verdictWorse   = "worse"
	verdictSame    = "noRelevantDifference"
	verdictTooFew  = "notEnough"
	maxVariants    = 20
	lowestEvents   = 5     // of each outcome, for the formulas to hold
	lowestValues   = 30    // per variant, when the result is a number
	unevenChance   = 0.001 // below this, the split is not by chance
	detectionPower = 0.8
)

func abTestMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		required("variant", typeString, "Field with the name of the version a person saw, e.g. page"),
		param("result", typeString, "With one item per person: field with what happened, true or false (or 1 or 0) for a conversion, or a number such as the amount spent", nil),
		param("visitors", typeString, "Instead of result, with one item per variant: field with the number of people", nil),
		param("conversions", typeString, "With visitors: field with how many of them did it", nil),
		param("control", typeAny, "The variant the others are compared with. Default: the first one in the items", nil),
		param("level", typeInt, "How sure to be before a difference counts, in percent: from 80 to 99", 95),
		param("minChange", "float64", "The smallest change that would matter to you, in percent of the control", 10),
		param("evenSplit", typeBool, "Warn when the variants did not get about the same number of people. Set false when that was on purpose", true),
	}, []workflow.ParameterSchema{
		param("items", typeList, "For each variant other than the control: variant, verdict (better, worse, noRelevantDifference or notEnough), difference, low, high, changePercent, pValue and neededPerVariant", nil),
		countOutput,
		param("variants", typeList, "For each variant: variant, count and mean, with conversions when the result is yes or no. mean is then the share that converted, from 0 to 1", nil),
		param("control", typeAny, "The variant the others were compared with", nil),
		param("winner", typeAny, "The variant with the highest mean among those that are better than the control. Null when none is", nil),
		param("warnings", typeList, "What makes the test doubtful, as {code, text}", nil),
	})
}

// arm is what is known of one variant.
type arm struct {
	name   any
	n      float64
	mean   float64
	spread float64 // sum of squared distances from the mean
	binary bool
	yes    float64
}

func (a *arm) add(x float64) {
	a.n++
	d := x - a.mean
	a.mean += d / a.n
	a.spread += d * (x - a.mean)
	a.yes += x
	a.binary = a.binary && (x == 0 || x == 1)
}

type abTester struct {
	run                                   *run
	variant, result, visitors, conversion string
	arms                                  []*arm
	found                                 map[string]*arm
	binary                                bool
	alpha, minChange                      float64
	warnings                              []any
}

func abTest(r *run) (map[string]any, error) {
	t, err := newABTester(r)
	if err != nil {
		return nil, err
	}
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	if err := items.each(t.collect); err != nil {
		return nil, err
	}
	control, err := t.control()
	if err != nil {
		return nil, err
	}
	t.binary = true
	for _, a := range t.arms {
		t.binary = t.binary && a.binary
	}
	// With several variants one of them looks good by chance, so each comparison has to be surer.
	t.alpha /= float64(len(t.arms) - 1)
	if err := t.checkSplit(); err != nil {
		return nil, err
	}
	rows, variants, winner := []any{}, make([]any, len(t.arms)), (*arm)(nil)
	for i, a := range t.arms {
		variants[i] = t.describe(a)
		if a == control {
			continue
		}
		row := t.compare(control, a)
		if row["verdict"] == verdictBetter && (winner == nil || a.mean > winner.mean) {
			winner = a
		}
		rows = append(rows, row)
	}
	out := map[string]any{
		"items": rows, "count": len(rows), "variants": variants, "control": control.name, "winner": nil,
		"warnings": append([]any{}, t.warnings...),
	}
	if winner != nil {
		out["winner"] = winner.name
	}
	return out, nil
}

func newABTester(r *run) (*abTester, error) {
	t := &abTester{run: r, found: map[string]*arm{}}
	var err error
	for name, field := range map[string]*string{"variant": &t.variant, "result": &t.result, "visitors": &t.visitors, "conversions": &t.conversion} {
		if *field, err = r.text(name); err != nil {
			return nil, err
		}
	}
	counted := t.visitors != "" && t.conversion != ""
	if t.variant == "" || (t.result != "") == counted || (t.visitors != "") != (t.conversion != "") {
		return nil, fmt.Errorf("%w: set variant, and either result, or visitors and conversions", ErrInput)
	}
	level, err := r.whole("level", 95, 80)
	if err != nil {
		return nil, err
	}
	if level > 99 {
		return nil, fmt.Errorf("%w: level must be at most 99", ErrInput)
	}
	t.alpha = 1 - float64(level)/100
	t.minChange, err = r.number("minChange", 10, 0.01)
	return t, err
}

func (t *abTester) collect(i int, item any) error {
	name, _ := lookup(item, t.variant)
	if isEmpty(name) {
		return nil
	}
	key := keyOf(name)
	a := t.found[key]
	if a == nil {
		if len(t.arms) == maxVariants {
			return fmt.Errorf("%w: at most %d variants", ErrInput, maxVariants)
		}
		a = &arm{name: name, binary: true}
		t.found[key], t.arms = a, append(t.arms, a)
	}
	var err error
	if t.result == "" {
		err = t.addCounts(a, item)
	} else {
		err = t.addResult(a, item)
	}
	if err != nil {
		return fmt.Errorf("item %d: %w", i, err)
	}
	return nil
}

func (t *abTester) addResult(a *arm, item any) error {
	v, _ := lookup(item, t.result)
	if yes, ok := v.(bool); ok {
		if yes {
			a.add(1)
		} else {
			a.add(0)
		}
		return nil
	}
	n, found, err := numberAt(item, t.result)
	if err != nil || !found {
		return err
	}
	a.add(n)
	return nil
}

func (t *abTester) addCounts(a *arm, item any) error {
	n, hasVisitors, err := numberAt(item, t.visitors)
	if err != nil {
		return err
	}
	yes, hasConversions, err := numberAt(item, t.conversion)
	if err != nil {
		return err
	}
	if !hasVisitors || !hasConversions || yes < 0 || yes > n || n != math.Trunc(n) || yes != math.Trunc(yes) {
		return fmt.Errorf("%w: %s and %s must be whole numbers, and there cannot be more conversions than visitors", ErrInput, t.visitors, t.conversion)
	}
	a.n, a.yes = a.n+n, a.yes+yes
	if a.n > 0 {
		a.mean = a.yes / a.n
	}
	return nil
}

func (t *abTester) control() (*arm, error) {
	if len(t.arms) < 2 {
		return nil, fmt.Errorf("%w: at least two variants are needed, found %d", ErrInput, len(t.arms))
	}
	name, err := t.run.value("control")
	if err != nil {
		return nil, err
	}
	if isEmpty(name) {
		return t.arms[0], nil
	}
	if a := t.found[keyOf(name)]; a != nil {
		return a, nil
	}
	return nil, fmt.Errorf("%w: no item has the variant %s, set as control", ErrInput, textOf(name))
}

// checkSplit looks for a sign that people were not assigned by chance, which spoils any result.
func (t *abTester) checkSplit() error {
	even, err := t.run.flag("evenSplit", true)
	if err != nil || !even {
		return err
	}
	total := 0.0
	for _, a := range t.arms {
		total += a.n
	}
	expected, distance := total/float64(len(t.arms)), 0.0
	if expected == 0 {
		return nil
	}
	for _, a := range t.arms {
		distance += (a.n - expected) * (a.n - expected) / expected
	}
	if (distuv.ChiSquared{K: float64(len(t.arms) - 1)}).Survival(distance) < unevenChance {
		t.warnings = append(t.warnings, map[string]any{
			"code": "unevenSplit",
			"text": "The variants did not get the same number of people, by more than chance explains. Check how people were assigned before trusting the result",
		})
	}
	return nil
}

func (t *abTester) describe(a *arm) map[string]any {
	out := map[string]any{"variant": a.name, "count": int(a.n), "mean": tidy(a.mean)}
	if t.binary {
		out["conversions"] = int(a.yes)
	}
	return out
}

// verdictOf is the comparison of one variant with the control.
type verdictOf struct{ difference, low, high, pValue, needed float64 }

func (t *abTester) compare(control, a *arm) map[string]any {
	v, enough := t.numbers(control, a), t.enough(control) && t.enough(a)
	if t.binary {
		v, enough = t.rates(control, a), t.enoughEvents(control, a)
	}
	relevant := math.Abs(control.mean) * t.minChange / 100
	verdict := verdictTooFew
	switch {
	case !enough:
	case v.pValue < t.alpha && v.difference > 0:
		verdict = verdictBetter
	case v.pValue < t.alpha && v.difference < 0:
		verdict = verdictWorse
	case v.low > -relevant && v.high < relevant:
		verdict = verdictSame
	}
	needed := any(nil)
	if !math.IsNaN(v.needed) && v.needed > 0 && v.needed < 1e12 {
		needed = int(math.Ceil(v.needed))
	}
	return map[string]any{
		"variant": a.name, "verdict": verdict, "difference": tidy(v.difference), "low": orNil(v.low), "high": orNil(v.high),
		"changePercent": percentOf(v.difference, math.Abs(control.mean)), "pValue": orNil(v.pValue), "neededPerVariant": needed,
	}
}

func (t *abTester) enough(a *arm) bool { return a.n >= lowestValues }

func (t *abTester) enoughEvents(a, b *arm) bool {
	share := (a.yes + b.yes) / (a.n + b.n)
	fewest := min(a.n, b.n)
	return fewest*share >= lowestEvents && fewest*(1-share) >= lowestEvents
}

func normalQuantile(p float64) float64 { return distuv.UnitNormal.Quantile(p) }

// rates compares two shares: a z-test, and the interval of Newcombe, which stays right for small shares.
func (t *abTester) rates(a, b *arm) verdictOf {
	v := verdictOf{difference: b.mean - a.mean}
	pooled := (a.yes + b.yes) / (a.n + b.n)
	z := v.difference / math.Sqrt(pooled*(1-pooled)*(1/a.n+1/b.n))
	v.pValue = 2 * distuv.UnitNormal.CDF(-math.Abs(z))
	sure := normalQuantile(1 - t.alpha/2)
	lowA, highA := wilson(a.mean, a.n, sure)
	lowB, highB := wilson(b.mean, b.n, sure)
	v.low = v.difference - math.Hypot(b.mean-lowB, highA-a.mean)
	v.high = v.difference + math.Hypot(highB-b.mean, a.mean-lowA)
	p, q := a.mean, a.mean*(1+t.minChange/100)
	v.needed = math.NaN()
	if p > 0 && q < 1 {
		middle := (p + q) / 2
		parts := sure*math.Sqrt(2*middle*(1-middle)) + normalQuantile(detectionPower)*math.Sqrt(p*(1-p)+q*(1-q))
		v.needed = parts * parts / ((q - p) * (q - p))
	}
	return v
}

// wilson is the interval of one share.
func wilson(p, n, z float64) (low, high float64) {
	middle := (p + z*z/(2*n)) / (1 + z*z/n)
	reach := z / (1 + z*z/n) * math.Sqrt(p*(1-p)/n+z*z/(4*n*n))
	return middle - reach, middle + reach
}

// numbers compares two means with Welch's test, as t-test does.
func (t *abTester) numbers(a, b *arm) verdictOf {
	v := verdictOf{difference: b.mean - a.mean}
	va, vb := a.spread/(a.n-1)/a.n, b.spread/(b.n-1)/b.n
	stdError := math.Sqrt(va + vb)
	freedom := (va + vb) * (va + vb) / (va*va/(a.n-1) + vb*vb/(b.n-1))
	if !(stdError > 0) || math.IsNaN(freedom) {
		return verdictOf{v.difference, math.NaN(), math.NaN(), math.NaN(), math.NaN()}
	}
	v.pValue = bothTails(v.difference/stdError, freedom)
	reach := stdError * distuv.StudentsT{Mu: 0, Sigma: 1, Nu: freedom}.Quantile(1-t.alpha/2)
	v.low, v.high = v.difference-reach, v.difference+reach
	parts := normalQuantile(1-t.alpha/2) + normalQuantile(detectionPower)
	relevant := math.Abs(a.mean) * t.minChange / 100
	v.needed = parts * parts * (va*a.n + vb*b.n) / (relevant * relevant)
	return v
}
