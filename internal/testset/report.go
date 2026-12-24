package testset

import (
	"slices"
	"strings"
)

// Report is the score of a run. While the run is in progress it covers the examples done so far.
type Report struct {
	// Total is how many examples the run has. Done is how many were tried.
	Total  int `json:"total"`
	Done   int `json:"done"`
	Passed int `json:"passed"`
	Failed int `json:"failed"`
	// Errors counts the examples that gave no answer. They count as wrong in every score.
	Errors int `json:"errors"`
	// PassRate is Passed divided by Done.
	PassRate *float64     `json:"passRate,omitempty"`
	Checks   []CheckScore `json:"checks"`

	PromptTokens     int `json:"promptTokens"`
	CompletionTokens int `json:"completionTokens"`
	// CostUSD is what the provider charged. It is left out when the cost of some example is unknown.
	CostUSD *float64 `json:"costUsd,omitempty"`
	// AverageMs is the average time of an example.
	AverageMs int64 `json:"averageMs"`
}

// CheckScore is the score of one check.
type CheckScore struct {
	Name string    `json:"name"`
	Kind CheckKind `json:"kind"`
	// Scored is how many examples have an expected value for the check.
	Scored   int      `json:"scored"`
	Passed   int      `json:"passed"`
	Accuracy *float64 `json:"accuracy,omitempty"`
	// Labels has the counts of each label, for label checks.
	Labels []LabelScore `json:"labels,omitempty"`
	// MacroF1 is the average F1 of the labels that were expected at least once.
	MacroF1 *float64 `json:"macroF1,omitempty"`
}

// LabelScore counts how often a label was given and missed.
type LabelScore struct {
	Label string `json:"label"`
	// Expected is how many examples should have the label.
	Expected      int `json:"expected"`
	TruePositives int `json:"truePositives"`
	// FalsePositives had the label and should not.
	FalsePositives int `json:"falsePositives"`
	// FalseNegatives should have the label and did not, also because the example gave no answer.
	FalseNegatives int `json:"falseNegatives"`
	// Precision is the part of the given labels that was right. It is left out when none was given.
	Precision *float64 `json:"precision,omitempty"`
	// Recall is the part of the expected labels that was found. It is left out when none was expected.
	Recall *float64 `json:"recall,omitempty"`
	F1     *float64 `json:"f1,omitempty"`
}

func newReport(checks []Check, results []*Result) Report {
	r := Report{Total: len(results), Checks: make([]CheckScore, 0, len(checks))}
	var duration, cost int64
	costKnown := true
	for _, result := range results {
		switch result.Status {
		case ResultPassed:
			r.Passed++
		case ResultFailed:
			r.Failed++
		case ResultError:
			r.Errors++
		default:
			continue
		}
		r.Done++
		r.PromptTokens += result.PromptTokens
		r.CompletionTokens += result.CompletionTokens
		duration += result.Duration.Milliseconds()
		switch {
		case result.CostNanoUSD != nil:
			cost += *result.CostNanoUSD
		case result.PromptTokens+result.CompletionTokens > 0:
			costKnown = false
		}
	}
	r.PassRate = ratio(r.Passed, r.Done)
	if r.Done > 0 {
		r.AverageMs = duration / int64(r.Done)
	}
	if costKnown && cost > 0 {
		dollars := float64(cost) / 1e9
		r.CostUSD = &dollars
	}
	for _, c := range checks {
		r.Checks = append(r.Checks, scoreCheck(c, results))
	}
	return r
}

func scoreCheck(c Check, results []*Result) CheckScore {
	out := CheckScore{Name: c.Name, Kind: c.Kind}
	labels := map[string]*LabelScore{}
	count := func(label string) *LabelScore {
		if labels[label] == nil {
			labels[label] = &LabelScore{Label: label}
		}
		return labels[label]
	}
	for _, result := range results {
		for _, s := range result.Scores {
			if s.Check != c.Name {
				continue
			}
			out.Scored++
			if s.Passed {
				out.Passed++
			}
			for _, label := range s.Expected {
				l := count(label)
				l.Expected++
				if slices.Contains(s.Actual, label) {
					l.TruePositives++
				} else {
					l.FalseNegatives++
				}
			}
			for _, label := range s.Actual {
				if !slices.Contains(s.Expected, label) {
					count(label).FalsePositives++
				}
			}
		}
	}
	out.Accuracy = ratio(out.Passed, out.Scored)

	var f1Sum float64
	var expected int
	for _, l := range labels {
		l.Precision = ratio(l.TruePositives, l.TruePositives+l.FalsePositives)
		l.Recall = ratio(l.TruePositives, l.Expected)
		l.F1 = ratio(2*l.TruePositives, 2*l.TruePositives+l.FalsePositives+l.FalseNegatives)
		if l.Expected > 0 {
			expected++
			f1Sum += *l.F1
		}
		out.Labels = append(out.Labels, *l)
	}
	slices.SortFunc(out.Labels, func(a, b LabelScore) int { return strings.Compare(a.Label, b.Label) })
	if expected > 0 {
		macro := f1Sum / float64(expected)
		out.MacroF1 = &macro
	}
	return out
}

func ratio(part, whole int) *float64 {
	if whole == 0 {
		return nil
	}
	v := float64(part) / float64(whole)
	return &v
}

// Comparison sets two runs of a test set side by side, on the examples both of them tried.
type Comparison struct {
	Base      RunReport `json:"base"`
	Candidate RunReport `json:"candidate"`
	// Compared is how many examples count in both reports.
	Compared int `json:"compared"`
	// LeftOut is how many do not, because they ran in only one of the runs or changed in between.
	LeftOut int `json:"leftOut"`
	// Fixed are the examples that only pass in the candidate, and Broken those that only pass in the base.
	Fixed  []string `json:"fixed"`
	Broken []string `json:"broken"`
	// ChecksChanged tells that the checks of the test set changed between the runs, so the pass rates
	// do not measure the same thing.
	ChecksChanged bool `json:"checksChanged"`
}

// RunReport is a run with its score.
type RunReport struct {
	Run
	Overrides   []Override `json:"overrides,omitempty"`
	Environment string     `json:"environment,omitempty"`
	Report      Report     `json:"report"`
}

// inBoth returns the results of each run for the examples that both tried with the same content, and how
// many other examples there are.
func inBoth(base, candidate []*Result) (a, b []*Result, leftOut int) {
	tried := make(map[ExampleRef]*Result, len(base))
	ids := make(map[string]bool, len(base))
	for _, r := range base {
		if r.Status != ResultPending {
			tried[r.Example] = r
		}
		ids[r.Example.ID] = true
	}
	for _, r := range candidate {
		ids[r.Example.ID] = true
		if other, ok := tried[r.Example]; ok && r.Status != ResultPending {
			a, b = append(a, other), append(b, r)
		}
	}
	return a, b, len(ids) - len(a)
}
