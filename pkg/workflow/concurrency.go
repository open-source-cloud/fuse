package workflow

// ConcurrencyConfig defines concurrency limits for a workflow or function
type ConcurrencyConfig struct {
	// Limit is the maximum number of concurrent executions
	Limit int `json:"limit" validate:"min=1,max=1000"`
	// Key is an optional expression over the trigger input that scopes the limit of a workflow
	// (e.g., "input.userId"). When set, the limit applies per unique key value, and executions
	// without a value share one limit. Functions ignore it.
	Key string `json:"key,omitempty"`
	// Priority is an optional expression over the trigger input that gives a number (e.g.
	// "input.urgent ? 60 : 0"). Of the executions that wait for the same limit, one with a higher
	// number starts first. Each point is worth one minute of waiting, so a low one still gets its
	// turn (ADR-0094). Functions ignore it.
	Priority string `json:"priority,omitempty"`
}
