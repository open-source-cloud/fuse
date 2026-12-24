package testset

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// maxLabelLength is how much of a label is stored. A model that ignores its labels can answer with a
// long text.
const maxLabelLength = 200

// score compares an answer with the expected value. Both are plain JSON values.
func (c Check) score(expected, actual any) Score {
	s := Score{Check: c.Name}
	switch c.Kind {
	case CheckLabel:
		want, _ := labelsOf(expected)
		got, ok := labelsOf(actual)
		s.Passed = ok && slices.Equal(want, got)
		s.Expected, s.Actual = clip(want), clip(got)
	case CheckNumber:
		want, _ := numberOf(expected)
		got, ok := numberOf(actual)
		// The small margin forgives the error of binary fractions, such as 0.3 - 0.2 > 0.1.
		s.Passed = ok && math.Abs(want-got) <= c.Tolerance+1e-9*math.Max(1, math.Abs(want))
	case CheckContains:
		want, _ := expected.(string)
		got, ok := actual.(string)
		s.Passed = ok && strings.Contains(strings.ToLower(got), strings.ToLower(strings.TrimSpace(want)))
	default:
		s.Passed = reflect.DeepEqual(expected, actual)
	}
	return s
}

// missing is the score of a check whose example gave no answer.
func (c Check) missing(expected any) Score {
	s := Score{Check: c.Name}
	if c.Kind == CheckLabel {
		want, _ := labelsOf(expected)
		s.Expected = clip(want)
	}
	return s
}

// labelsOf reads a label or a list of labels, sorted and without repetition. Booleans and numbers count
// as labels, because ai/decide answers with them. Null and an empty text are no label.
func labelsOf(v any) ([]string, bool) {
	list, isList := v.([]any)
	if !isList {
		list = []any{v}
	}
	labels := make([]string, 0, len(list))
	for _, item := range list {
		var label string
		switch value := item.(type) {
		case nil:
		case string:
			label = strings.TrimSpace(value)
		case bool:
			label = strconv.FormatBool(value)
		default:
			n, ok := numberOf(value)
			if !ok {
				return nil, false
			}
			label = strconv.FormatFloat(n, 'f', -1, 64)
		}
		if label != "" {
			labels = append(labels, label)
		}
	}
	slices.Sort(labels)
	return slices.Compact(labels), true
}

func clip(labels []string) []string {
	out := make([]string, 0, len(labels))
	for _, label := range labels {
		out = append(out, storable(label, maxLabelLength))
	}
	return slices.Compact(out)
}

// storable cuts a text and drops what PostgreSQL refuses in one.
func storable(text string, limit int) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "\uFFFD"), "\x00", "")
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}

func numberOf(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case string:
		// Models often write a number as text.
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

// plain turns a value of a step into plain JSON values, which is what expected values are made of.
func plain(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(raw, &out)
	return out, err
}
