package repositories

import "github.com/open-source-cloud/fuse/internal/testset"

// TestSetRepository stores test sets, their runs and their scores (ADR-0083).
type TestSetRepository interface {
	testset.Store
}

// TestResultRow is a result with one label of one of its scores. A result has a row for each label, a
// score without labels has one row, and so has a result without scores.
type TestResultRow struct {
	testset.Result
	Check  *string
	Passed *bool
	Side   *string
	Label  *string
}

// LabelExpected and LabelActual are the sides of a label.
const (
	LabelExpected = "expected"
	LabelActual   = "actual"
)

// AppendTestResult adds a row to the results read so far. The rows must come ordered by position and
// check.
func AppendTestResult(results []*testset.Result, row *TestResultRow) []*testset.Result {
	if len(results) == 0 || results[len(results)-1].Position != row.Position {
		results = append(results, &row.Result)
	}
	if row.Check == nil {
		return results
	}
	last := results[len(results)-1]
	if n := len(last.Scores); n == 0 || last.Scores[n-1].Check != *row.Check {
		last.Scores = append(last.Scores, testset.Score{Check: *row.Check, Passed: *row.Passed})
	}
	score := &last.Scores[len(last.Scores)-1]
	if row.Label == nil {
		return results
	}
	if *row.Side == LabelExpected {
		score.Expected = append(score.Expected, *row.Label)
	} else {
		score.Actual = append(score.Actual, *row.Label)
	}
	return results
}
