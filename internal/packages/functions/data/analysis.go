package data

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// AnalysisPackageID is the id of the analysis package: functions that each answer one question about
// a business, on top of what the data and statistics packages do. It lives here for the same reason
// as StatsPackageID.
const AnalysisPackageID = "fuse/pkg/analysis"

// Function ids of the analysis package
const (
	ReconcileFunctionID = "reconcile"
	AnomaliesFunctionID = "anomalies"
	ForecastFunctionID  = "forecast"
	ABCFunctionID       = "abc-curve"
	SegmentsFunctionID  = "segments"
	ScenariosFunctionID = "scenarios"
	ScheduleFunctionID  = "schedule"
	ChooseFunctionID    = "choose"
	ABTestFunctionID    = "ab-test"
)

// NewAnalysis creates the analysis package.
func NewAnalysis(store *files.Store) *workflow.Package {
	return workflow.NewPackage(
		AnalysisPackageID,
		workflow.NewFunction(ReconcileFunctionID, reconcileMetadata(), large(store, reconcile, "leftFile", "rightFile")),
		workflow.NewFunction(AnomaliesFunctionID, anomaliesMetadata(), large(store, anomalies, "rowsFile")),
		workflow.NewFunction(ForecastFunctionID, forecastMetadata(), large(store, forecast, "rowsFile")),
		workflow.NewFunction(ABCFunctionID, abcMetadata(), large(store, abcCurve, "rowsFile")),
		workflow.NewFunction(SegmentsFunctionID, segmentsMetadata(), large(store, segments, "rowsFile")),
		workflow.NewFunction(ScenariosFunctionID, scenariosMetadata(), large(store, scenarios, "rowsFile")),
		workflow.NewFunction(ScheduleFunctionID, scheduleMetadata(), large(store, schedule, "rowsFile")),
		workflow.NewFunction(ChooseFunctionID, chooseMetadata(), large(store, choose, "rowsFile")),
		workflow.NewFunction(ABTestFunctionID, abTestMetadata(), large(store, abTest, "rowsFile")),
	)
}

// number returns an optional number that is at least lowest.
func (r *run) number(name string, def, lowest float64) (float64, error) {
	v, err := r.value(name)
	if err != nil || v == nil {
		return def, err
	}
	switch v.(type) {
	case int, float64:
		if n := toFloat(v); n >= lowest {
			return n, nil
		}
	}
	return 0, fmt.Errorf("%w: %s must be a number of at least %v", ErrInput, name, lowest)
}

// day is a calendar date, as days since 1970-01-01.
type day int

const secondsPerDay = 24 * 60 * 60

func dayOf(t time.Time) day {
	// The date as it is written: the time zone does not move it to another day.
	return day(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).Unix() / secondsPerDay)
}

func (d day) time() time.Time { return time.Unix(int64(d)*secondsPerDay, 0).UTC() }

func (d day) String() string { return d.time().Format(time.DateOnly) }

// parseDay reads a date in ISO format, with or without a time.
func parseDay(v any) (day, error) {
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		for _, layout := range isoLayouts {
			if t, err := time.Parse(layout, s); err == nil {
				if t.Year() < 1 {
					break
				}
				return dayOf(t), nil
			}
		}
	}
	return 0, fmt.Errorf("%w: use convert first, to get dates as YYYY-MM-DD", unreadable(v, "a date"))
}

// dayAt reads the date of an item. found is false for a missing, null or empty value.
func dayAt(item any, field string) (d day, found bool, err error) {
	v, _ := lookup(item, field)
	if isEmpty(v) {
		return 0, false, nil
	}
	if d, err = parseDay(v); err != nil {
		return 0, false, fmt.Errorf("%s: %w", field, err)
	}
	return d, true, nil
}

// dayInput reads an optional input that holds a date.
func (r *run) dayInput(name string) (d day, set bool, err error) {
	s, err := r.text(name)
	if err != nil || s == "" {
		return 0, false, err
	}
	if d, err = parseDay(s); err != nil {
		return 0, false, fmt.Errorf("%w: %s must be a date as YYYY-MM-DD", ErrInput, name)
	}
	return d, true, nil
}

// tidy removes the noise that sums of decimals carry, such as 0.30000000000000004.
func tidy(f float64) any {
	if math.Abs(f) < 1e9 {
		f = math.Round(f*1e6)/1e6 + 0 // + 0 turns -0 into 0
	}
	return orNil(f)
}
