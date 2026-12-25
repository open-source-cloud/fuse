package data

import (
	"math"

	"gonum.org/v1/gonum/mat"
)

// Forecasts use exponential smoothing with additive errors (Hyndman and Athanasopoulos, Forecasting:
// Principles and Practice, chapter 8): a level, an optional trend that fades out and an optional season,
// each corrected by a share of the last miss. The best of the four combinations is chosen by AICc.

// weights are the shares, from 0 to 1.
type weights struct{ level, trend, damping, season float64 }

type model struct {
	weights
	hasTrend  bool
	season    int // periods in a season, 0 without one
	sigma     float64
	freedom   int
	criterion float64 // AICc, the lower the better

	lastLevel, lastTrend float64
	seasons              []float64 // the coming season, from the next period on
}

func (m *model) name() string {
	switch {
	case m.hasTrend && m.season > 0:
		return "trend and season"
	case m.season > 0:
		return "season"
	case m.hasTrend:
		return "trend"
	}
	return "level"
}

func (m *model) states() int {
	n := 1
	if m.hasTrend {
		n++
	}
	if m.season > 0 {
		n += m.season - 1 // the parts of a season add up to 0
	}
	return n
}

// parameters counts everything that is estimated, for the comparison between models.
func (m *model) parameters() int {
	n := m.states() + 2 // the level weight and sigma
	if m.hasTrend {
		n += 2
	}
	if m.season > 0 {
		n++
	}
	return n
}

func (m *model) forecast(ahead int) []float64 {
	out := make([]float64, ahead)
	step, fade := 0.0, 1.0
	for h := range out {
		fade *= m.damping
		step += fade
		out[h] = m.lastLevel + step*m.lastTrend
		if m.season > 0 {
			out[h] += m.seasons[h%m.season]
		}
	}
	return out
}

// growth is how many times the error of the first period the error of period h is.
func (m *model) growth(h int) float64 {
	sum, step, fade := 1.0, 0.0, 1.0
	for j := 1; j < h; j++ {
		fade *= m.damping
		step += fade
		c := m.level + m.trend*step
		if m.season > 0 && j%m.season == 0 {
			c += m.weights.season
		}
		sum += c * c
	}
	return math.Sqrt(sum)
}

// bestModel fits the combinations that the history allows and returns the best one.
func bestModel(values []float64, season int, stop func() error) (*model, error) {
	var best *model
	for _, candidate := range []model{{}, {hasTrend: true}, {season: season}, {hasTrend: true, season: season}} {
		if err := stop(); err != nil {
			return nil, err
		}
		if len(values) < 2*candidate.season || len(values) <= candidate.parameters()+1 {
			continue
		}
		if fit := fitModel(values, candidate); fit != nil && (best == nil || fit.criterion < best.criterion) {
			best = fit
		}
	}
	if best == nil {
		return nil, errNoModel
	}
	return best, nil
}

// fitModel looks for the weights with the smallest misses: from a few starting points, it moves one
// weight at a time by ever smaller steps.
func fitModel(values []float64, m model) *model {
	starts := []weights{{0.1, 0.01, 0.95, 0.05}, {0.5, 0.05, 0.9, 0.1}, {0.9, 0.1, 0.8, 0.05}}
	var best *model
	try := func(w weights) bool {
		candidate := m
		candidate.weights = m.allowed(w)
		if !candidate.fit(values) || (best != nil && candidate.sigma >= best.sigma*(1-1e-9)) {
			return false
		}
		best = &candidate
		return true
	}
	first := starts[0]
	for _, w := range starts {
		if try(w) {
			first = w
		}
	}
	for step := 0.2; best != nil && step > 0.01; step /= 2 {
		for moved := true; moved; {
			moved = false
			for _, w := range neighbors(first, step) {
				if try(w) {
					first, moved = best.weights, true
				}
			}
		}
	}
	return best
}

func neighbors(w weights, step float64) []weights {
	out := make([]weights, 0, 8)
	for _, d := range []float64{step, -step} {
		out = append(out,
			weights{w.level + d, w.trend, w.damping, w.season}, weights{w.level, w.trend + d, w.damping, w.season},
			weights{w.level, w.trend, w.damping + d, w.season}, weights{w.level, w.trend, w.damping, w.season + d})
	}
	return out
}

// allowed keeps the weights where the model is stable.
func (m *model) allowed(w weights) weights {
	between := func(x, low, high float64) float64 { return max(low, min(high, x)) }
	out := weights{level: between(w.level, 0, 1)}
	if m.hasTrend {
		out.trend, out.damping = between(w.trend, 0, out.level), between(w.damping, 0.8, 0.98)
	}
	if m.season > 0 {
		out.season = between(w.season, 0, 1-out.level)
	}
	return out
}

// fit finds where the level, the trend and the season started. A miss is a straight-line function of
// them once the weights are fixed, so this is a least squares problem with one exact answer.
func (m *model) fit(values []float64) bool {
	k, n := m.states(), len(values)
	// Column 0 follows the values from a start at 0. Each other column follows the effect of one state.
	paths := make([]path, k+1)
	for i := range paths {
		paths[i] = m.path(i)
	}
	cross, right := mat.NewSymDense(k, nil), mat.NewVecDense(k, nil)
	misses := make([]float64, k+1)
	total := 0.0
	for _, y := range values {
		for i := range paths {
			target := 0.0
			if i == 0 {
				target = y
			}
			misses[i] = paths[i].advance(m, target)
		}
		total += misses[0] * misses[0]
		for i := range k {
			right.SetVec(i, right.AtVec(i)-misses[i+1]*misses[0])
			for j := i; j < k; j++ {
				cross.SetSym(i, j, cross.At(i, j)+misses[i+1]*misses[j+1])
			}
		}
	}
	for i := range k {
		cross.SetSym(i, i, cross.At(i, i)*(1+1e-10)+1e-12)
	}
	var chol mat.Cholesky
	var start mat.VecDense
	if !chol.Factorize(cross) || chol.SolveVecTo(&start, right) != nil {
		return false
	}
	squares := max(total-mat.Dot(&start, right), 1e-20*total)
	m.freedom = n - m.parameters() + 1
	m.sigma = math.Sqrt(squares / float64(m.freedom))
	p := float64(m.parameters())
	m.criterion = float64(n)*math.Log(max(squares, math.SmallestNonzeroFloat64)/float64(n)) + 2*p + 2*p*(p+1)/(float64(n)-p-1)
	m.finish(paths, &start)
	return !math.IsNaN(m.criterion)
}

// finish puts the paths together into the state after the last value.
func (m *model) finish(paths []path, start *mat.VecDense) {
	m.seasons = make([]float64, m.season)
	for i, p := range paths {
		share := 1.0
		if i > 0 {
			share = start.AtVec(i - 1)
		}
		m.lastLevel += share * p.level
		m.lastTrend += share * p.trend
		for j := range m.seasons {
			m.seasons[j] += share * p.seasons[(p.at+j)%m.season]
		}
	}
}

// path is the state of a model as it goes through the history.
type path struct {
	level, trend float64
	seasons      []float64
	at           int
}

// path returns the start of column i: nothing, or 1 in one of the states.
func (m *model) path(i int) path {
	p := path{seasons: make([]float64, m.season)}
	switch {
	case i == 1:
		p.level = 1
	case i == 2 && m.hasTrend:
		p.trend = 1
	case i > 0:
		first := m.states() - m.season + 2 // column of the first part of the season
		p.seasons[i-first] = 1
		p.seasons[m.season-1] = -1
	}
	return p
}

// advance moves one period on and returns the miss.
func (p *path) advance(m *model, y float64) float64 {
	p.trend *= m.damping
	p.level += p.trend
	miss := y - p.level
	if m.season > 0 {
		miss -= p.seasons[p.at]
		p.seasons[p.at] += m.weights.season * miss
		p.at = (p.at + 1) % m.season
	}
	p.level += m.level * miss
	p.trend += m.trend * miss
	return miss
}
