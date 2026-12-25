package workflow

// SpendLimitConfig caps what the AI nodes of a workflow may spend, in US dollars (ADR-0058). A limit
// that is not set does not apply.
type SpendLimitConfig struct {
	// RunUSD caps one run of the workflow. A sub-workflow is a run of its own.
	RunUSD *float64 `json:"runUsd,omitempty" validate:"omitempty,gt=0"`
	// DayUSD caps all runs of the workflow in one day, in UTC.
	DayUSD *float64 `json:"dayUsd,omitempty" validate:"omitempty,gt=0"`
	// MonthUSD caps all runs of the workflow in one calendar month, in UTC.
	MonthUSD *float64 `json:"monthUsd,omitempty" validate:"omitempty,gt=0"`
}
