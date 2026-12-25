package data

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	maxOptions = 2000
	maxLimits  = 20
	// chooseWork is how many options may be looked at before the best answer so far is given.
	chooseWork = 200_000_000
)

func chooseMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		required("value", typeString, "Field with what an item is worth, e.g. profit"),
		required("limits", typeObject, "What the chosen items may use together, as {field: most}, e.g. {\"cost\": 10000, \"hours\": 40}"),
	}, []workflow.ParameterSchema{
		param("items", typeList, "The items to choose, in the order given", nil),
		countOutput,
		param("rejected", typeList, "The other items", nil),
		param("total", "float64", "What the chosen items are worth", nil),
		param("used", typeObject, "How much of each limit they use", nil),
		param("exact", typeBool, "True when no other choice is worth more. False when the search was cut short", nil),
		param("bestPossible", "float64", "No choice can be worth more than this", nil),
	})
}

// chooser searches for the best set of whole items within several limits.
type chooser struct {
	run    *run
	value  []float64
	costs  [][]float64 // by limit, then option
	room   []float64
	orders [][]int // options by worth per unit of each limit
	order  []int   // the order in which options are decided
	place  []int   // where each option is in order

	taken, best []bool
	bestValue   float64
	work        int
}

func choose(r *run) (map[string]any, error) {
	items, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	options, err := r.held(items)
	if err != nil {
		return nil, err
	}
	if len(options) > maxOptions {
		return nil, fmt.Errorf("%w: at most %d items: use filter first", ErrStateTooLarge, maxOptions)
	}
	names, c, err := newChooser(r, options)
	if err != nil {
		return nil, err
	}
	possible := c.bound(0, 0, c.room)
	exact, err := c.search(0, 0, c.room)
	if err != nil {
		return nil, err
	}
	if exact {
		possible = c.bestValue
	}
	chosen, rejected, used := []any{}, []any{}, map[string]any{}
	for i, item := range options {
		if c.best[i] {
			chosen = append(chosen, item)
		} else {
			rejected = append(rejected, item)
		}
	}
	for l, name := range names {
		sum := 0.0
		for i, cost := range c.costs[l] {
			if c.best[i] {
				sum += cost
			}
		}
		used[name] = tidy(sum)
	}
	return map[string]any{
		"items": chosen, "count": len(chosen), "rejected": rejected, "used": used,
		"total": tidy(c.bestValue), "exact": exact, "bestPossible": tidy(possible),
	}, nil
}

func newChooser(r *run, options []map[string]any) ([]string, *chooser, error) {
	value, err := r.text("value")
	if err != nil {
		return nil, nil, err
	}
	limits, err := r.object("limits")
	if err != nil {
		return nil, nil, err
	}
	names := sortedKeys(limits)
	if value == "" || len(names) == 0 || len(names) > maxLimits {
		return nil, nil, fmt.Errorf("%w: value and from 1 to %d limits are required", ErrInput, maxLimits)
	}
	c := &chooser{run: r, taken: make([]bool, len(options)), best: make([]bool, len(options))}
	read := func(field string) ([]float64, error) {
		out := make([]float64, len(options))
		for i, item := range options {
			n, found, err := numberAt(item, field)
			if err == nil && !found {
				err = fmt.Errorf("%w: %s is missing", ErrInput, field)
			}
			if err != nil {
				return nil, fmt.Errorf("item %d: %w", i, err)
			}
			out[i] = n
		}
		return out, nil
	}
	if c.value, err = read(value); err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		most, found, err := numberAt(map[string]any{"n": limits[name]}, "n")
		if err != nil || !found || most < 0 {
			return nil, nil, fmt.Errorf("%w: limits.%s must be a number of at least 0", ErrInput, name)
		}
		costs, err := read(name)
		if err != nil {
			return nil, nil, err
		}
		if at := slices.IndexFunc(costs, func(n float64) bool { return n < 0 }); at >= 0 {
			return nil, nil, fmt.Errorf("%w: item %d: %s cannot be below 0", ErrInput, at, name)
		}
		c.costs, c.room = append(c.costs, costs), append(c.room, most+rounding(most))
	}
	c.sortOptions()
	return names, c, nil
}

func (c *chooser) sortOptions() {
	useful := []int{}
	for i, v := range c.value {
		fits := v > 0
		for l, costs := range c.costs {
			fits = fits && costs[i] <= c.room[l]
		}
		if fits {
			useful = append(useful, i)
		}
	}
	if len(c.costs) > 1 {
		c.combineLimits(useful)
	}
	for l := range c.costs {
		c.orders = append(c.orders, c.byWorth(useful, c.costs[l]))
	}
	c.order = c.orders[len(c.orders)-1]
	c.place = make([]int, len(c.value))
	for at, i := range c.order {
		c.place[i] = at
	}
}

func (c *chooser) byWorth(options []int, costs []float64) []int {
	order := slices.Clone(options)
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(c.value[b]*costs[a], c.value[a]*costs[b]) })
	return order
}

// combineLimits adds a limit that is a weighted sum of the others. Any choice that keeps them keeps this
// one too, and with the right weights it says much more about what is possible than each of them alone.
func (c *chooser) combineLimits(options []int) {
	weights := make([]float64, len(c.costs))
	for l := range weights {
		weights[l] = 1
	}
	var best []float64
	lowest, bestRoom := math.Inf(1), 0.0
	costs := make([]float64, len(c.value))
	const rounds = 100
	for round := range rounds {
		room := 0.0
		clear(costs)
		for l, w := range weights {
			room += w
			for _, i := range options {
				costs[i] += w * c.costs[l][i] / c.room[l]
			}
		}
		all := room
		used, value := make([]float64, len(weights)), 0.0
		for _, i := range c.byWorth(options, costs) {
			part := 1.0
			if costs[i] > room {
				part = room / costs[i]
			}
			room -= part * costs[i]
			value += part * c.value[i]
			for l := range used {
				used[l] += part * c.costs[l][i] / c.room[l]
			}
			if part < 1 {
				break
			}
		}
		if value < lowest {
			lowest, best, bestRoom = value, slices.Clone(costs), all
		}
		// A limit that this answer breaks has to count more.
		for l := range weights {
			weights[l] *= math.Exp((min(used[l], 3) - 1) * (1 - float64(round)/rounds))
		}
	}
	c.costs = append(c.costs, best)
	c.room = append(c.room, bestRoom*(1+1e-12))
}

// bound is more than any choice among the options from position at on can add up to: for each limit, it
// fills the room with the options that use it best, the last one in part.
func (c *chooser) bound(at int, value float64, room []float64) float64 {
	lowest := math.Inf(1)
	for l, order := range c.orders {
		sum, left := value, room[l]
		for _, i := range order {
			c.work++
			if c.place[i] < at {
				continue
			}
			if cost := c.costs[l][i]; cost > left {
				sum += c.value[i] * left / cost
				break
			}
			left -= c.costs[l][i]
			sum += c.value[i]
		}
		lowest = min(lowest, sum)
	}
	return lowest
}

// search decides one option after the other, and leaves a branch that cannot beat the best choice so far.
func (c *chooser) search(at int, value float64, room []float64) (exact bool, err error) {
	if value > c.bestValue {
		c.bestValue = value
		copy(c.best, c.taken)
	}
	if at == len(c.order) {
		return true, nil
	}
	if c.run.ctx.Err() != nil {
		return false, c.run.timeoutError()
	}
	if c.bound(at, value, room) <= c.bestValue+rounding(c.bestValue) {
		return true, nil
	}
	if c.work > chooseWork {
		return false, nil
	}
	option := c.order[at]
	left := make([]float64, len(room))
	fits := true
	for l := range room {
		left[l] = room[l] - c.costs[l][option]
		fits = fits && left[l] >= 0
	}
	exact = true
	if fits {
		c.taken[option] = true
		exact, err = c.search(at+1, value+c.value[option], left)
		c.taken[option] = false
		if err != nil {
			return false, err
		}
	}
	without, err := c.search(at+1, value, room)
	return exact && without, err
}
