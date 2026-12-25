package testset

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestScore(t *testing.T) {
	tests := map[string]struct {
		check            Check
		expected, actual any
		passed           bool
	}{
		"same label":             {Check{Kind: CheckLabel}, "a", " a ", true},
		"case matters":           {Check{Kind: CheckLabel}, "a", "A", false},
		"labels in any order":    {Check{Kind: CheckLabel}, []any{"a", "b"}, []any{"b", "a", "b"}, true},
		"one label missing":      {Check{Kind: CheckLabel}, []any{"a", "b"}, []any{"a"}, false},
		"no label":               {Check{Kind: CheckLabel}, nil, []any{}, true},
		"boolean label":          {Check{Kind: CheckLabel}, true, "true", true},
		"number label":           {Check{Kind: CheckLabel}, 2.0, "2", true},
		"object is not a label":  {Check{Kind: CheckLabel}, nil, map[string]any{}, false},
		"number":                 {Check{Kind: CheckNumber}, 10.5, "10.5", true},
		"within the tolerance":   {Check{Kind: CheckNumber, Tolerance: 0.1}, 0.2, 0.3, true},
		"outside the tolerance":  {Check{Kind: CheckNumber, Tolerance: 0.1}, 0.2, 0.31, false},
		"not a number":           {Check{Kind: CheckNumber}, 0.0, "none", false},
		"no number":              {Check{Kind: CheckNumber}, 0.0, nil, false},
		"contains":               {Check{Kind: CheckContains}, "refund", "We will REFUND you", true},
		"does not contain":       {Check{Kind: CheckContains}, "refund", "No", false},
		"equal objects":          {Check{Kind: CheckEquals}, map[string]any{"a": []any{1.0}}, map[string]any{"a": []any{1.0}}, true},
		"text and number differ": {Check{Kind: CheckEquals}, "1", 1.0, false},
		"equal null":             {Check{Kind: CheckEquals}, nil, nil, true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.passed, tt.check.score(tt.expected, tt.actual).Passed)
		})
	}
}

func TestStorable(t *testing.T) {
	assert.Equal(t, "ab", storable("a\x00b", 10))
	assert.Equal(t, "çã", storable("çãe", 2))
	assert.Equal(t, "\uFFFD", storable("\xff", 10))
	assert.Len(t, clip([]string{strings.Repeat("x", 300)})[0], maxLabelLength)
}

func TestReportWithoutAKnownCost(t *testing.T) {
	cost := int64(5)
	report := newReport(nil, []*Result{
		{Status: ResultPassed, PromptTokens: 1, CostNanoUSD: &cost},
		{Status: ResultPassed, PromptTokens: 1},
	})

	assert.Nil(t, report.CostUSD, "a part of the cost would look like all of it")
}
