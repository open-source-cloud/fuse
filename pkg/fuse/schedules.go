package fuse

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Status of a scheduled run.
const (
	ScheduleRunWaiting  = "waiting"  // starts when the run before it ends
	ScheduleRunStarting = "starting" // its workflow is not saved yet
	ScheduleRunStarted  = "started"  // its workflow is open
	ScheduleRunEnded    = "ended"    // its workflow ended
	ScheduleRunSkipped  = "skipped"  // never starts, another run was still going
)

// Status of a backfill.
const (
	BackfillRunning   = "running"
	BackfillFinished  = "finished"
	BackfillCancelled = "cancelled"
)

// Schedule is the cron trigger of a schema and where it stands.
type Schedule struct {
	SchemaID    string     `json:"schemaId"`
	Expression  string     `json:"expression"`
	Timezone    string     `json:"timezone,omitempty"`
	Overlap     string     `json:"overlap,omitempty"`
	CatchUp     string     `json:"catchUp,omitempty"`
	Paused      bool       `json:"paused"`
	PausedAt    *time.Time `json:"pausedAt,omitempty"`
	PauseReason string     `json:"pauseReason,omitempty"`
	// NextRuns is empty while the schedule is paused.
	NextRuns []time.Time `json:"nextRuns"`
	// Error says why the schedule never runs.
	Error string `json:"error,omitempty"`
}

// ScheduleList holds every schedule, ordered by schema.
type ScheduleList struct {
	Items []Schedule `json:"items"`
}

// ScheduleRun is one run of a schedule. Status is one of the ScheduleRun* constants.
type ScheduleRun struct {
	WorkflowID string `json:"workflowId"`
	// ScheduledFor is the time the run stands for, not the time it started.
	ScheduledFor  time.Time `json:"scheduledFor"`
	Status        string    `json:"status"`
	WorkflowState string    `json:"workflowState,omitempty"`
	BackfillID    string    `json:"backfillId,omitempty"`
}

// ScheduleRunList is one page of the runs of a schedule, latest first.
type ScheduleRunList struct {
	Items    []ScheduleRun `json:"items"`
	Total    int           `json:"total"`
	Page     int           `json:"page"`
	Size     int           `json:"size"`
	LastPage int           `json:"lastPage"`
}

// ListScheduleRunsOptions selects a page. The zero value is the first page.
type ListScheduleRunsOptions struct {
	Page int
	Size int
}

// CreateBackfillRequest asks for the runs of a past period. From and To are dates in the timezone
// of the schedule (2026-12-31) or times in RFC3339 format, and both are part of the period.
type CreateBackfillRequest struct {
	From string `json:"from"`
	// To defaults to From.
	To string `json:"to,omitempty"`
	// Rerun also runs the times that already ran.
	Rerun bool `json:"rerun,omitempty"`
	// Concurrency is how many runs may be open at once (default 1, at most 50).
	Concurrency int `json:"concurrency,omitempty"`
}

// Backfill is a past period that runs, or ran. Status is one of the Backfill* constants.
type Backfill struct {
	ID string `json:"id"`
	// Origin is request, catch-up or resume.
	Origin      string     `json:"origin"`
	Status      string     `json:"status"`
	From        time.Time  `json:"from"`
	To          time.Time  `json:"to"`
	Rerun       bool       `json:"rerun"`
	Concurrency int        `json:"concurrency"`
	Runs        int        `json:"runs"`
	CreatedAt   time.Time  `json:"createdAt"`
	EndedAt     *time.Time `json:"endedAt,omitempty"`
}

// BackfillList holds the backfills of a schedule, latest first.
type BackfillList struct {
	Items []Backfill `json:"items"`
}

// CreateBackfillResponse is a new backfill and how many runs it will start.
type CreateBackfillResponse struct {
	Backfill Backfill `json:"backfill"`
	Slots    int      `json:"slots"`
}

// ListSchedules lists the schedule of every schema with a cron trigger (GET /v1/schedules).
func (c *Client) ListSchedules(ctx context.Context) (*ScheduleList, error) {
	var out ScheduleList
	if err := c.do(ctx, http.MethodGet, "/v1/schedules", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSchedule returns the schedule of a schema (GET /v1/schemas/{schemaID}/schedule).
func (c *Client) GetSchedule(ctx context.Context, schemaID string) (*Schedule, error) {
	var out Schedule
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "schemas", schemaID, "schedule"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PauseSchedule starts no more runs until ResumeSchedule
// (POST /v1/schemas/{schemaID}/schedule/pause). The reason is optional.
func (c *Client) PauseSchedule(ctx context.Context, schemaID, reason string) (*Schedule, error) {
	body := struct {
		Reason string `json:"reason,omitempty"`
	}{reason}
	var out Schedule
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "schemas", schemaID, "schedule", "pause"), nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResumeSchedule starts running again (POST /v1/schemas/{schemaID}/schedule/resume). runMissed also
// runs the times that passed while the schedule was paused, oldest first.
func (c *Client) ResumeSchedule(ctx context.Context, schemaID string, runMissed bool) (*Schedule, error) {
	body := struct {
		RunMissed bool `json:"runMissed,omitempty"`
	}{runMissed}
	var out Schedule
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "schemas", schemaID, "schedule", "resume"), nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListScheduleRuns lists the runs of a schedule (GET /v1/schemas/{schemaID}/schedule/runs).
func (c *Client) ListScheduleRuns(ctx context.Context, schemaID string, opts ListScheduleRunsOptions) (*ScheduleRunList, error) {
	q := url.Values{}
	setInt(q, "page", opts.Page)
	setInt(q, "size", opts.Size)
	var out ScheduleRunList
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "schemas", schemaID, "schedule", "runs"), q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateBackfill runs a past period (POST /v1/schemas/{schemaID}/schedule/backfills).
func (c *Client) CreateBackfill(ctx context.Context, schemaID string, req CreateBackfillRequest) (*CreateBackfillResponse, error) {
	var out CreateBackfillResponse
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "schemas", schemaID, "schedule", "backfills"), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListBackfills lists the backfills of a schedule (GET /v1/schemas/{schemaID}/schedule/backfills).
func (c *Client) ListBackfills(ctx context.Context, schemaID string) (*BackfillList, error) {
	var out BackfillList
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "schemas", schemaID, "schedule", "backfills"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CancelBackfill starts no more runs of a backfill
// (POST /v1/schemas/{schemaID}/schedule/backfills/{backfillID}/cancel).
func (c *Client) CancelBackfill(ctx context.Context, schemaID, backfillID string) (*Backfill, error) {
	var out Backfill
	path := pathEscape("v1", "schemas", schemaID, "schedule", "backfills", backfillID, "cancel")
	if err := c.do(ctx, http.MethodPost, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
