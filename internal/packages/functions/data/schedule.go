package data

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	maxJobs     = 500
	maxMachines = 50
	// scheduleWork is how many jobs may be placed while looking for a better plan.
	scheduleWork = 20_000_000

	unitHours   = "hours"
	unitMinutes = "minutes"
)

func scheduleMetadata() workflow.FunctionMetadata {
	return statMetadata([]workflow.ParameterSchema{
		required("start", typeString, "When the plan begins, as 2026-12-26T08:00:00-03:00"),
		required("machines", typeList, "The names of the machines or people, or {name, from} when one is free only later"),
		required("duration", typeString, "Field with how long a job takes"),
		param("unit", typeString, "Unit of duration and setup: hours (default) or minutes", unitHours).OneOf(unitHours, unitMinutes),
		param("due", typeString, "Field with when a job must be ready. A date without a time is the end of that day", nil),
		param("priority", typeString, "Field with how much a late hour of this job counts. Default 1", nil),
		param("allowed", typeString, "Field with the machine, or list of machines, that can do the job. Empty means any", nil),
		param("setupBy", typeString, "Field that needs a change of the machine when it differs from the job before, e.g. color", nil),
		param("setup", "float64", "How long that change takes", 0),
	}, []workflow.ParameterSchema{
		param("items", typeList, "The jobs by machine and start, each with a field plan: {machine, position, start, end, lateHours}. lateHours is null without a due date", nil),
		countOutput,
		param("lateJobs", typeInt, "Jobs that end after they are due", nil),
		param("lateHours", "float64", "Sum of their late hours", nil),
		param("end", typeString, "When the last job ends", nil),
		param("machines", typeList, "For each machine: name, jobs, busyHours, setupHours and end", nil),
		param("inOrder", typeObject, "The same jobs in the order given, each on the first free machine, to compare: lateJobs, lateHours and end", nil),
	})
}

// job and machine count time in minutes from the start of the plan.
type job struct {
	item     map[string]any
	duration float64
	due      float64 // infinite without one
	weight   float64
	allowed  []bool // by machine, nil for any
	setup    string
}

type machine struct {
	name string
	from float64
}

// queues is the order of the jobs on each machine.
type queues [][]int

// planCost is compared from left to right.
type planCost struct{ late, end, sum float64 }

func (a planCost) less(b planCost) bool {
	for _, pair := range [][2]float64{{a.late, b.late}, {a.end, b.end}, {a.sum, b.sum}} {
		if math.Abs(pair[0]-pair[1]) > 1e-6 {
			return pair[0] < pair[1]
		}
	}
	return false
}

type scheduler struct {
	run      *run
	start    time.Time
	jobs     []job
	machines []machine
	setup    float64
	work     int
}

func schedule(r *run) (map[string]any, error) {
	s, err := newScheduler(r)
	if err != nil {
		return nil, err
	}
	given := make([]int, len(s.jobs))
	for i := range given {
		given[i] = i
	}
	inOrder := s.dispatch(given)
	best, bestCost := inOrder, s.total(inOrder)
	// Each of these orders is known to be good for one kind of queue. The best one is then improved.
	for _, before := range []func(a, b job) float64{
		func(a, b job) float64 { return compareTimes(a.due, b.due) },
		func(a, b job) float64 { return a.duration/a.weight - b.duration/b.weight },
		func(a, b job) float64 { return b.duration - a.duration },
	} {
		order := slices.Clone(given)
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(before(s.jobs[a], s.jobs[b]), 0) })
		if p := s.dispatch(order); s.total(p).less(bestCost) {
			best, bestCost = p, s.total(p)
		}
	}
	if best, err = s.improve(clonePlan(best)); err != nil {
		return nil, err
	}
	return s.output(best, inOrder), nil
}

// compareTimes compares times that may be infinite.
func compareTimes(a, b float64) float64 { return float64(cmp.Compare(a, b)) }

func clonePlan(p queues) queues {
	out := make(queues, len(p))
	for i := range p {
		out[i] = slices.Clone(p[i])
	}
	return out
}

func newScheduler(r *run) (*scheduler, error) {
	s := &scheduler{run: r}
	text, err := r.text("start")
	if err != nil {
		return nil, err
	}
	if s.start, _, err = parseMoment(text, time.UTC); err != nil {
		return nil, fmt.Errorf("%w: start must be a time such as 2026-12-26T08:00:00-03:00", ErrInput)
	}
	unit, err := r.choice("unit", unitHours, unitMinutes)
	if err != nil {
		return nil, err
	}
	minutes := map[string]float64{unitHours: 60, unitMinutes: 1}[unit]
	if s.setup, err = r.number("setup", 0, 0); err != nil {
		return nil, err
	}
	s.setup *= minutes
	if err := s.readMachines(); err != nil {
		return nil, err
	}
	source, err := r.itemsSource()
	if err != nil {
		return nil, err
	}
	items, err := r.held(source)
	if err != nil {
		return nil, err
	}
	if len(items) > maxJobs {
		return nil, fmt.Errorf("%w: at most %d jobs", ErrStateTooLarge, maxJobs)
	}
	fields := map[string]string{}
	for _, name := range []string{"duration", "due", "priority", "allowed", "setupBy"} {
		if fields[name], err = r.text(name); err != nil {
			return nil, err
		}
	}
	if fields["duration"] == "" {
		return nil, fmt.Errorf("%w: duration is required", ErrInput)
	}
	for i, item := range items {
		j, err := s.readJob(item, fields, minutes)
		if err != nil {
			return nil, fmt.Errorf("item %d: %w", i, err)
		}
		s.jobs = append(s.jobs, j)
	}
	return s, nil
}

// parseMoment reads a time. One without a zone is in the zone given. dateOnly says that there was no time.
func parseMoment(v any, zone *time.Location) (at time.Time, dateOnly bool, err error) {
	s, _ := v.(string)
	for _, layout := range isoLayouts {
		if t, err := time.ParseInLocation(layout, strings.TrimSpace(s), zone); err == nil {
			return t, layout == time.DateOnly, nil
		}
	}
	return at, false, unreadable(v, "a time")
}

func (s *scheduler) minutes(t time.Time) float64 { return t.Sub(s.start).Minutes() }

func (s *scheduler) readMachines() error {
	list, err := s.run.list("machines")
	if err != nil {
		return err
	}
	if len(list) == 0 || len(list) > maxMachines {
		return fmt.Errorf("%w: machines needs from 1 to %d entries", ErrInput, maxMachines)
	}
	for i, entry := range list {
		m := machine{}
		switch e := entry.(type) {
		case string:
			m.name = e
		case map[string]any:
			m.name, _ = e["name"].(string)
			if !isEmpty(e["from"]) {
				from, _, err := parseMoment(e["from"], s.start.Location())
				if err != nil {
					return fmt.Errorf("machines[%d].from: %w", i, err)
				}
				m.from = max(0, s.minutes(from))
			}
		}
		if m.name == "" || s.machine(m.name) >= 0 {
			return fmt.Errorf("%w: machines[%d] needs a name of its own", ErrInput, i)
		}
		s.machines = append(s.machines, m)
	}
	return nil
}

func (s *scheduler) machine(name string) int {
	return slices.IndexFunc(s.machines, func(m machine) bool { return m.name == name })
}

func (s *scheduler) readJob(item map[string]any, fields map[string]string, minutes float64) (job, error) {
	j := job{item: item, due: math.Inf(1), weight: 1}
	if _, exists := item["plan"]; exists {
		return j, fmt.Errorf("%w: it already has a field plan: rename it with pick first", ErrInput)
	}
	n, found, err := numberAt(item, fields["duration"])
	if err != nil {
		return j, err
	}
	if !found || n <= 0 || n*minutes > 1e7 {
		return j, fmt.Errorf("%w: %s must be above 0, and shorter than 19 years", ErrInput, fields["duration"])
	}
	j.duration = n * minutes
	if v, _ := lookup(item, fields["due"]); fields["due"] != "" && !isEmpty(v) {
		due, dateOnly, err := parseMoment(v, s.start.Location())
		if err != nil {
			return j, fmt.Errorf("%s: %w", fields["due"], err)
		}
		if dateOnly {
			due = due.AddDate(0, 0, 1)
		}
		j.due = s.minutes(due)
	}
	if fields["priority"] != "" {
		if n, found, err = numberAt(item, fields["priority"]); err != nil {
			return j, err
		}
		if found {
			j.weight = n
		}
		if j.weight <= 0 {
			return j, fmt.Errorf("%w: %s must be above 0", ErrInput, fields["priority"])
		}
	}
	if fields["setupBy"] != "" {
		v, _ := lookup(item, fields["setupBy"])
		j.setup = keyOf(v)
	}
	if fields["allowed"] != "" {
		v, _ := lookup(item, fields["allowed"])
		if j.allowed, err = s.allowed(v); err != nil {
			return j, err
		}
	}
	return j, nil
}

func (s *scheduler) allowed(v any) ([]bool, error) {
	names, isList := v.([]any)
	if isEmpty(v) || (isList && len(names) == 0) {
		return nil, nil
	}
	if !isList {
		names = []any{v}
	}
	out := make([]bool, len(s.machines))
	for _, name := range names {
		at := s.machine(textOf(name))
		if at < 0 {
			return nil, fmt.Errorf("%w: %s is not one of the machines", ErrInput, textOf(name))
		}
		out[at] = true
	}
	return out, nil
}

func (s *scheduler) fits(j, m int) bool { return s.jobs[j].allowed == nil || s.jobs[j].allowed[m] }

// change is the setup between two jobs. The first job of a machine needs none.
func (s *scheduler) change(before, next int) float64 {
	if before < 0 || s.jobs[before].setup == s.jobs[next].setup {
		return 0
	}
	return s.setup
}

// dispatch gives each job, in this order, to the machine that ends it first.
func (s *scheduler) dispatch(order []int) queues {
	p := make(queues, len(s.machines))
	free, last := make([]float64, len(p)), make([]int, len(p))
	for m := range p {
		free[m], last[m] = s.machines[m].from, -1
	}
	for _, j := range order {
		best, end := -1, math.Inf(1)
		for m := range p {
			if e := free[m] + s.change(last[m], j) + s.jobs[j].duration; s.fits(j, m) && e < end {
				best, end = m, e
			}
		}
		p[best], free[best], last[best] = append(p[best], j), end, j
	}
	return p
}

// walk goes through the jobs of one machine in time.
func (s *scheduler) walk(m int, order []int, visit func(j int, start, end float64)) {
	at, before := s.machines[m].from, -1
	for _, j := range order {
		start := at + s.change(before, j)
		at = start + s.jobs[j].duration
		visit(j, start, at)
		before = j
	}
}

func (s *scheduler) cost(m int, order []int) planCost {
	c := planCost{}
	s.work += len(order) + 1
	s.walk(m, order, func(j int, _, end float64) {
		c.late += s.jobs[j].weight * max(0, end-s.jobs[j].due)
		c.end = end
		c.sum += end
	})
	return c
}

func sumCosts(costs []planCost) planCost {
	out := planCost{}
	for _, c := range costs {
		out = planCost{out.late + c.late, max(out.end, c.end), out.sum + c.sum}
	}
	return out
}

func (s *scheduler) total(p queues) planCost {
	costs := make([]planCost, len(p))
	for m := range p {
		costs[m] = s.cost(m, p[m])
	}
	return sumCosts(costs)
}

// improver moves one job, or swaps two, for as long as that makes the plan better.
type improver struct {
	s     *scheduler
	plan  queues
	costs []planCost
	total planCost
}

func (s *scheduler) improve(p queues) (queues, error) {
	im := &improver{s: s, plan: p, costs: make([]planCost, len(p))}
	for m := range p {
		im.costs[m] = s.cost(m, p[m])
	}
	im.total = sumCosts(im.costs)
	for better := true; better && s.work < scheduleWork; {
		better = false
		for j := range s.jobs {
			if s.run.ctx.Err() != nil {
				return nil, s.run.timeoutError()
			}
			if im.move(j) || im.swap(j) {
				better = true
			}
			if s.work >= scheduleWork {
				break
			}
		}
	}
	return im.plan, nil
}

func (im *improver) find(j int) (m, at int) {
	for m, order := range im.plan {
		if at := slices.Index(order, j); at >= 0 {
			return m, at
		}
	}
	return -1, -1
}

// try keeps new orders for one or two machines when they make the plan better.
func (im *improver) try(a int, orderA []int, b int, orderB []int) bool {
	costs := slices.Clone(im.costs)
	costs[a] = im.s.cost(a, orderA)
	if a != b {
		costs[b] = im.s.cost(b, orderB)
	}
	total := sumCosts(costs)
	if !total.less(im.total) {
		return false
	}
	im.costs, im.total, im.plan[a] = costs, total, slices.Clone(orderA)
	if a != b {
		im.plan[b] = slices.Clone(orderB)
	}
	return true
}

func (im *improver) move(j int) (moved bool) {
	for to := range im.plan {
		if !im.s.fits(j, to) {
			continue
		}
		for at := 0; ; at++ {
			from, was := im.find(j)
			without := slices.Delete(slices.Clone(im.plan[from]), was, was+1)
			target := without
			if to != from {
				target = im.plan[to]
			}
			if at > len(target) {
				break
			}
			moved = im.try(to, slices.Insert(slices.Clone(target), at, j), from, without) || moved
		}
	}
	return moved
}

func (im *improver) swap(j int) (swapped bool) {
	for other := j + 1; other < len(im.s.jobs); other++ {
		a, atA := im.find(j)
		b, atB := im.find(other)
		if !im.s.fits(j, b) || !im.s.fits(other, a) {
			continue
		}
		orderA, orderB := slices.Clone(im.plan[a]), slices.Clone(im.plan[b])
		if a == b {
			orderB = orderA
		}
		orderA[atA], orderB[atB] = other, j
		swapped = im.try(a, orderA, b, orderB) || swapped
	}
	return swapped
}

func (s *scheduler) output(best, inOrder queues) map[string]any {
	items, machines := make([]any, 0, len(s.jobs)), make([]any, len(best))
	for m, order := range best {
		busy, position, last := 0.0, 0, s.machines[m].from
		s.walk(m, order, func(j int, start, end float64) {
			position++
			busy += s.jobs[j].duration
			last = end
			late := any(nil)
			if !math.IsInf(s.jobs[j].due, 1) {
				late = tidy(max(0, end-s.jobs[j].due) / 60)
			}
			item := copyOf(s.jobs[j].item)
			item["plan"] = map[string]any{
				"machine": s.machines[m].name, "position": position, "start": s.clock(start), "end": s.clock(end), "lateHours": late,
			}
			items = append(items, item)
		})
		machines[m] = map[string]any{
			"name": s.machines[m].name, "jobs": len(order), "busyHours": tidy(busy / 60),
			"setupHours": tidy((last - s.machines[m].from - busy) / 60), "end": s.clock(last),
		}
	}
	out := s.figures(best)
	out["items"], out["count"], out["machines"], out["inOrder"] = items, len(items), machines, s.figures(inOrder)
	return out
}

func (s *scheduler) clock(minutes float64) string {
	return s.start.Add(time.Duration(minutes * float64(time.Minute))).Round(time.Second).Format(time.RFC3339)
}

func (s *scheduler) figures(p queues) map[string]any {
	jobs, late, last := 0, 0.0, 0.0
	for m, order := range p {
		s.walk(m, order, func(j int, _, end float64) {
			if over := end - s.jobs[j].due; over > 1e-6 {
				jobs++
				late += over
			}
			last = max(last, end)
		})
	}
	return map[string]any{"lateJobs": jobs, "lateHours": tidy(late / 60), "end": s.clock(last)}
}
