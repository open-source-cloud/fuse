package data

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	statusMatched   = "matched"
	statusReview    = "review"
	statusLeftOnly  = "leftOnly"
	statusRightOnly = "rightOnly"

	reasonAlternatives = "alternatives"
	reasonAmount       = "amount"
	reasonDate         = "date"
	reasonMissing      = "missingValue"

	byKey    = "key"
	byAmount = "amount"

	// maxPairs caps the possible pairs held at once, 12 bytes each.
	maxPairs = 5_000_000
)

func reconcileMetadata() workflow.FunctionMetadata {
	return metadata([]workflow.ParameterSchema{
		param("left", typeList, "First list of records, e.g. the sales. Required without leftFile", nil),
		param("right", typeList, "Second list of records, e.g. the bank statement. Required without rightFile", nil),
		param("leftFile", typeObject, "Instead of left: the rowsFile output of an earlier node", nil),
		param("rightFile", typeObject, "Instead of right: the rowsFile output of an earlier node", nil),
		required("amount", typeAny, "Field with the amount: a name, or {left, right} when the names differ. A payment must have the same sign on both sides"),
		param("date", typeAny, "Field with the date, given like amount. Without it, dates are not compared", nil),
		param("key", typeAny, "Field with an id that both sides share, given like amount, e.g. a payment id. The same key always matches, and two different keys never do", nil),
		param("text", typeAny, "Field with a description, given like amount. Words in common say which of several records is the right one", nil),
		param("days", typeInt, "How many days apart two dates may be", 3),
		param("tolerance", "float64", "How far apart two amounts may be, e.g. 0.05", 0),
		param("tolerancePercent", "float64", "The same as a percentage of the left amount, e.g. 5 for card fees of up to 5%. The larger of the two is used", 0),
		largeOutput[0], largeOutput[1],
	}, []workflow.ParameterSchema{
		param("items", typeList, "Every record once, as {status, reason, by, left, right, amountDifference, days, alternatives}. status is matched, review, leftOnly or rightOnly", nil),
		countOutput, rowsFileOutput,
		param("matched", typeInt, "Pairs that no other record fits as well", nil),
		param("review", typeInt, "Pairs a person should look at: reason says why", nil),
		param("leftOnly", typeInt, "Left records without a pair", nil),
		param("rightOnly", typeInt, "Right records without a pair", nil),
		param("totals", typeObject, "Sums of the amounts: left, right, difference, leftOnly, rightOnly, and pairDifference for the pairs whose amounts differ", nil),
	})
}

// fieldPair reads an input that names one field, or one on each side.
func (r *run) fieldPair(name string) (pair [2]string, err error) {
	v, err := r.value(name)
	if err != nil {
		return pair, err
	}
	switch e := v.(type) {
	case nil:
		return pair, nil
	case string:
		return [2]string{e, e}, nil
	case map[string]any:
		left, _ := e["left"].(string)
		right, _ := e["right"].(string)
		if left != "" && right != "" {
			return [2]string{left, right}, nil
		}
	}
	return pair, fmt.Errorf("%w: %s must be a field name or {left, right}", ErrInput, name)
}

// record is what decides the pair of one item.
type record struct {
	item      map[string]any
	amount    float64
	hasAmount bool
	day       day
	hasDay    bool
	key       string
	words     []string
	pair      int32 // index on the other side, or -1
	by        string
	doubt     int32 // of the pair
	others    int   // records that this one fits as well as its pair
}

type reconciler struct {
	run                     *run
	amount, date, key, text [2]string
	days                    int
	tolerance, percent      float64
	sides                   [2][]record
}

func reconcile(r *run) (map[string]any, error) {
	c, err := newReconciler(r)
	if err != nil {
		return nil, err
	}
	if err := c.matchKeys(); err != nil {
		return nil, err
	}
	if err := c.matchAmounts(); err != nil {
		return nil, err
	}
	return c.output()
}

func newReconciler(r *run) (*reconciler, error) {
	c := &reconciler{run: r}
	var err error
	for name, pair := range map[string]*[2]string{"amount": &c.amount, "date": &c.date, "key": &c.key, "text": &c.text} {
		if *pair, err = r.fieldPair(name); err != nil {
			return nil, err
		}
	}
	if c.amount[0] == "" {
		return nil, fmt.Errorf("%w: amount is required", ErrInput)
	}
	if c.days, err = r.whole("days", 3, 0); err != nil {
		return nil, err
	}
	if c.tolerance, err = r.number("tolerance", 0, 0); err != nil {
		return nil, err
	}
	if c.percent, err = r.number("tolerancePercent", 0, 0); err != nil {
		return nil, err
	}
	for side, name := range []string{"left", "right"} {
		if c.sides[side], err = c.records(side, name); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (c *reconciler) records(side int, name string) ([]record, error) {
	source, err := c.run.source(name, name+"File")
	if err != nil {
		return nil, err
	}
	items, err := c.run.held(source)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	out := make([]record, len(items))
	for i, item := range items {
		if err := c.run.step(); err != nil {
			return nil, err
		}
		if out[i], err = c.record(side, item); err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", name, i, err)
		}
	}
	return out, nil
}

func (c *reconciler) record(side int, item map[string]any) (record, error) {
	rec := record{item: item, pair: -1}
	var err error
	if rec.amount, rec.hasAmount, err = numberAt(item, c.amount[side]); err != nil {
		return rec, err
	}
	if c.date[side] != "" {
		if rec.day, rec.hasDay, err = dayAt(item, c.date[side]); err != nil {
			return rec, err
		}
	}
	if c.key[side] != "" {
		if v, _ := lookup(item, c.key[side]); !isEmpty(v) {
			rec.key = strings.TrimSpace(textOf(v)) // 123 in one file is often "123" in the other
		}
	}
	if c.text[side] != "" {
		v, _ := lookup(item, c.text[side])
		rec.words = wordsOf(textOf(v))
	}
	return rec, nil
}

// wordsOf gives the different words of a text in order, without accents and case.
func wordsOf(s string) []string {
	plain, _, err := transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), s)
	if err != nil {
		plain = s
	}
	words := strings.FieldsFunc(strings.ToLower(plain), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	slices.Sort(words)
	return slices.Compact(words)
}

// sharedWords is the share of the shorter text that is also in the other one, from 0 to 1. Banks add
// words of their own, so the longer text must not count against the pair.
func sharedWords(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	shared := 0
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch cmp.Compare(a[i], b[j]) {
		case 0:
			shared, i, j = shared+1, i+1, j+1
		case -1:
			i++
		default:
			j++
		}
	}
	return float64(shared) / float64(min(len(a), len(b)))
}

// candidate is a possible pair. The lowest cost is the best one.
type candidate struct {
	left, right int32
	cost        int32
}

// A cost has two parts. The doubt is what says whether two records are the same payment: an amount that
// is not equal, or a text that shares no words, is a doubt of 1000 each. The distance, up to
// maxDistance, only puts pairs with the same doubt in order, by amount and date.
const (
	maxDistance = 100_000 - 1
	doubtScale  = 1000
)

func (p candidate) doubt() int32 { return p.cost / (maxDistance + 1) }

func (c *reconciler) candidate(l, r int, spread float64) candidate {
	a, b := &c.sides[0][l], &c.sides[1][r]
	doubt, distance := 0.0, 0.0
	if apart := math.Abs(a.amount - b.amount); apart > rounding(a.amount) {
		doubt++
		distance += apart / max(spread, apart)
	}
	if c.text[0] != "" {
		doubt += 1 - sharedWords(a.words, b.words)
	}
	if a.hasDay && b.hasDay {
		distance += min(1, float64(daysApart(a, b))/float64(max(1, c.days)))
	}
	cost := math.Round(doubt*doubtScale)*(maxDistance+1) + math.Floor(distance/2*maxDistance)
	return candidate{left: int32(l), right: int32(r), cost: int32(cost)} // #nosec G115 -- a list holds at most maxValues
}

func daysApart(a, b *record) int { return int(max(a.day-b.day, b.day-a.day)) }

// spread is how far from amount the other side may be.
func (c *reconciler) spread(amount float64) float64 {
	return max(c.tolerance, math.Abs(amount)*c.percent/100)
}

// rounding is what two equal amounts may differ by because decimals are not exact.
func rounding(amount float64) float64 { return 1e-9 * max(1, math.Abs(amount)) }

func (c *reconciler) add(pairs []candidate, l, r int, spread float64) ([]candidate, error) {
	if len(pairs) == maxPairs {
		return nil, fmt.Errorf("%w: more than %d possible pairs: set key, or lower days and tolerance", ErrStateTooLarge, maxPairs)
	}
	return append(pairs, c.candidate(l, r, spread)), nil
}

func (c *reconciler) matchKeys() error {
	if c.key[0] == "" {
		return nil
	}
	index := map[string][]int{}
	for i := range c.sides[1] {
		if key := c.sides[1][i].key; key != "" {
			index[key] = append(index[key], i)
		}
	}
	var pairs []candidate
	for l := range c.sides[0] {
		rec := &c.sides[0][l]
		if rec.key == "" {
			continue
		}
		for _, r := range index[rec.key] {
			if err := c.run.step(); err != nil {
				return err
			}
			var err error
			// Any amount is accepted here, so the cost is measured against the amount itself.
			if pairs, err = c.add(pairs, l, r, math.Abs(rec.amount)); err != nil {
				return err
			}
		}
	}
	return c.choose(pairs, byKey)
}

func (c *reconciler) matchAmounts() error {
	right := c.sides[1]
	order := make([]int, 0, len(right))
	for i := range right {
		if c.open(1, i) {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(right[a].amount, right[b].amount) })
	var pairs []candidate
	for l := range c.sides[0] {
		if !c.open(0, l) {
			continue
		}
		rec := &c.sides[0][l]
		spread := c.spread(rec.amount)
		reach := spread + rounding(rec.amount)
		from := sort.Search(len(order), func(i int) bool { return right[order[i]].amount >= rec.amount-reach })
		for _, r := range order[from:] {
			if err := c.run.step(); err != nil {
				return err
			}
			if right[r].amount > rec.amount+reach {
				break
			}
			if (rec.key != "" && right[r].key != "") || (c.date[0] != "" && daysApart(rec, &right[r]) > c.days) {
				continue
			}
			var err error
			if pairs, err = c.add(pairs, l, r, spread); err != nil {
				return err
			}
		}
	}
	return c.choose(pairs, byAmount)
}

// open says whether a record can still be matched by its amount.
func (c *reconciler) open(side, i int) bool {
	rec := &c.sides[side][i]
	return rec.pair < 0 && rec.hasAmount && (rec.hasDay || c.date[side] == "")
}

// choose takes the best pairs first, so a good pair is never broken to make another one. Among pairs
// that are equally good it makes as many as possible.
func (c *reconciler) choose(pairs []candidate, by string) error {
	slices.SortFunc(pairs, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.cost, b.cost), cmp.Compare(a.left, b.left), cmp.Compare(a.right, b.right))
	})
	for start := 0; start < len(pairs); {
		end := start
		tier := []candidate{}
		for ; end < len(pairs) && pairs[end].cost == pairs[start].cost; end++ {
			if p := pairs[end]; c.sides[0][p.left].pair < 0 && c.sides[1][p.right].pair < 0 {
				tier = append(tier, p)
			}
		}
		if err := c.chooseTier(tier, by); err != nil {
			return err
		}
		start = end
	}
	c.countOthers(pairs)
	return nil
}

// countOthers finds the pairs that could as well be another pair. A closer date or amount is no proof,
// so only a lower doubt settles it.
func (c *reconciler) countOthers(pairs []candidate) {
	left, right := c.sides[0], c.sides[1]
	for _, p := range pairs {
		if l, r := &left[p.left], &right[p.right]; l.pair != p.right {
			doubt := p.doubt()
			if l.pair >= 0 && doubt <= l.doubt && (r.pair < 0 || doubt <= r.doubt) {
				l.others++
			}
			if r.pair >= 0 && doubt <= r.doubt && (l.pair < 0 || doubt <= l.doubt) {
				r.others++
			}
		}
	}
}

// chooseTier matches pairs of the same cost, sorted by left and then right.
func (c *reconciler) chooseTier(tier []candidate, by string) error {
	left, right := c.sides[0], c.sides[1]
	t := &tierSearch{c: c, tier: tier, from: map[int32]int{}, seen: map[int32]int{}}
	starts := []int{}
	for i, p := range tier {
		if i == 0 || tier[i-1].left != p.left {
			t.from[p.left] = i
			starts = append(starts, i)
		}
	}
	for _, i := range starts {
		t.round++
		if _, err := t.place(i); err != nil {
			return err
		}
	}
	for _, i := range starts {
		if rec := &left[tier[i].left]; rec.pair >= 0 {
			rec.by, rec.doubt, right[rec.pair].doubt = by, tier[i].doubt(), tier[i].doubt()
		}
	}
	return nil
}

// tierSearch is the usual search for the most pairs: a record may take the pair of another one that
// can be placed elsewhere.
type tierSearch struct {
	c     *reconciler
	tier  []candidate
	from  map[int32]int
	seen  map[int32]int
	round int
}

func (t *tierSearch) place(start int) (bool, error) {
	l := t.tier[start].left
	left, right := t.c.sides[0], t.c.sides[1]
	take := func(r int32) { left[l].pair, right[r].pair = r, l }
	for i := start; i < len(t.tier) && t.tier[i].left == l; i++ {
		if r := t.tier[i].right; right[r].pair < 0 {
			take(r)
			return true, nil
		}
	}
	for i := start; i < len(t.tier) && t.tier[i].left == l; i++ {
		if err := t.c.run.step(); err != nil {
			return false, err
		}
		r := t.tier[i].right
		if t.seen[r] == t.round {
			continue
		}
		t.seen[r] = t.round
		moved, err := t.place(t.from[right[r].pair])
		if err != nil {
			return false, err
		}
		if moved {
			take(r)
			return true, nil
		}
	}
	return false, nil
}

func (c *reconciler) output() (map[string]any, error) {
	counts := map[string]int{statusMatched: 0, statusReview: 0, statusLeftOnly: 0, statusRightOnly: 0}
	sums := map[string]float64{"left": 0, "right": 0, statusLeftOnly: 0, statusRightOnly: 0, "pairDifference": 0}
	out, err := c.run.emit(func(add func(any) error) error {
		for i := range c.sides[0] {
			rec := &c.sides[0][i]
			sums["left"] += rec.amount
			row := c.alone(rec, statusLeftOnly, "left")
			if rec.pair >= 0 {
				row = c.together(rec, &c.sides[1][rec.pair])
				sums["pairDifference"] += c.sides[1][rec.pair].amount - rec.amount
			} else {
				sums[statusLeftOnly] += rec.amount
			}
			counts[row["status"].(string)]++
			if err := add(row); err != nil {
				return err
			}
		}
		for i := range c.sides[1] {
			rec := &c.sides[1][i]
			sums["right"] += rec.amount
			if rec.pair >= 0 {
				continue
			}
			sums[statusRightOnly] += rec.amount
			counts[statusRightOnly]++
			if err := add(c.alone(rec, statusRightOnly, "right")); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for name, n := range counts {
		out[name] = n
	}
	sums["difference"] = sums["right"] - sums["left"]
	totals := map[string]any{}
	for name, f := range sums {
		totals[name] = tidy(f)
	}
	out["totals"] = totals
	return out, nil
}

// alone is the row of a record without a pair.
func (c *reconciler) alone(rec *record, status, side string) map[string]any {
	row := map[string]any{"status": status, side: rec.item}
	if !rec.hasAmount || (c.date[0] != "" && !rec.hasDay) {
		row["reason"] = reasonMissing
	}
	return row
}

func (c *reconciler) together(left, right *record) map[string]any {
	others := max(left.others, right.others)
	row := map[string]any{
		"status": statusMatched, "by": left.by, "left": left.item, "right": right.item, "alternatives": others,
	}
	reason := ""
	if others > 0 {
		reason = reasonAlternatives
	}
	if left.hasDay && right.hasDay {
		row["days"] = int(right.day - left.day)
		if daysApart(left, right) > c.days {
			reason = reasonDate
		}
	}
	switch {
	case !left.hasAmount || !right.hasAmount:
		reason = reasonMissing
	default:
		row["amountDifference"] = tidy(right.amount - left.amount)
		if math.Abs(right.amount-left.amount) > c.spread(left.amount)+rounding(left.amount) {
			reason = reasonAmount
		}
	}
	if reason != "" {
		row["status"], row["reason"] = statusReview, reason
	}
	return row
}
