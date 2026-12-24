package dtos

import (
	"time"

	"github.com/open-source-cloud/fuse/internal/schedule"
)

// ScheduleDTO is the cron trigger of a schema and where it stands.
type ScheduleDTO struct {
	SchemaID    string     `json:"schemaId" example:"daily-download"`
	Expression  string     `json:"expression" example:"0 6 * * *"`
	Timezone    string     `json:"timezone,omitempty" example:"America/Sao_Paulo"`
	Overlap     string     `json:"overlap,omitempty" example:"allow"` // allow, skip, wait or cancel
	CatchUp     string     `json:"catchUp,omitempty" example:"none"`  // none, last or all
	Paused      bool       `json:"paused"`
	PausedAt    *time.Time `json:"pausedAt,omitempty"`
	PauseReason string     `json:"pauseReason,omitempty"`
	// NextRuns are the next times it runs. It is empty while the schedule is paused.
	NextRuns []time.Time `json:"nextRuns"`
	// Error says why the schedule never runs.
	Error string `json:"error,omitempty"`
}

// ScheduleListResponse holds every schedule, ordered by schema.
type ScheduleListResponse struct {
	Items []ScheduleDTO `json:"items"`
}

// PauseScheduleRequest is the body of a pause.
type PauseScheduleRequest struct {
	Reason string `json:"reason,omitempty" example:"The source is under maintenance"`
}

// ResumeScheduleRequest is the body of a resume.
type ResumeScheduleRequest struct {
	// RunMissed also runs the times that passed while the schedule was paused, oldest first.
	RunMissed bool `json:"runMissed,omitempty"`
}

// ScheduleRunDTO is one run of a schedule.
type ScheduleRunDTO struct {
	WorkflowID string `json:"workflowId"`
	// ScheduledFor is the time the run stands for, not the time it started.
	ScheduledFor time.Time `json:"scheduledFor"`
	Status       string    `json:"status"` // waiting, starting, started, ended or skipped
	// WorkflowState is the state of the workflow. It is empty while there is none.
	WorkflowState string `json:"workflowState,omitempty"`
	BackfillID    string `json:"backfillId,omitempty"`
}

// ScheduleRunListResponse is one page of the runs of a schedule, latest first.
type ScheduleRunListResponse struct {
	Items    []ScheduleRunDTO `json:"items"`
	Total    int              `json:"total"`
	Page     int              `json:"page"`
	Size     int              `json:"size"`
	LastPage int              `json:"lastPage"`
}

// CreateBackfillRequest asks for the runs of a past period.
type CreateBackfillRequest struct {
	// From is a date in the timezone of the schedule, or a time in RFC3339 format.
	From string `json:"from" example:"2026-12-01"`
	// To is the end of the period and part of it. Empty means the same as From.
	To string `json:"to,omitempty" example:"2026-12-23"`
	// Rerun also runs the times that already ran.
	Rerun bool `json:"rerun,omitempty"`
	// Concurrency is how many runs may be open at once (default 1, at most 50).
	Concurrency int `json:"concurrency,omitempty" example:"1"`
}

// BackfillDTO is a past period that runs, or ran.
type BackfillDTO struct {
	ID          string     `json:"id"`
	Origin      string     `json:"origin"` // request, catch-up or resume
	Status      string     `json:"status"` // running, finished or cancelled
	From        time.Time  `json:"from"`
	To          time.Time  `json:"to"`
	Rerun       bool       `json:"rerun"`
	Concurrency int        `json:"concurrency"`
	Runs        int        `json:"runs"` // runs created so far
	CreatedAt   time.Time  `json:"createdAt"`
	EndedAt     *time.Time `json:"endedAt,omitempty"`
}

// BackfillListResponse holds the backfills of a schedule, latest first.
type BackfillListResponse struct {
	Items []BackfillDTO `json:"items"`
}

// CreateBackfillResponse is a new backfill and how many runs it will start.
type CreateBackfillResponse struct {
	Backfill BackfillDTO `json:"backfill"`
	Slots    int         `json:"slots" example:"23"`
}

// ToScheduleRunDTO converts a run.
func ToScheduleRunDTO(run *schedule.Run) ScheduleRunDTO {
	return ScheduleRunDTO{
		WorkflowID: run.WorkflowID, ScheduledFor: run.ScheduledFor, Status: string(run.Status),
		WorkflowState: run.WorkflowState, BackfillID: run.BackfillID,
	}
}

// ToBackfillDTO converts a backfill.
func ToBackfillDTO(b *schedule.Backfill) BackfillDTO {
	return BackfillDTO{
		ID: b.ID, Origin: string(b.Origin), Status: string(b.Status), From: b.From, To: b.To, Rerun: b.Rerun,
		Concurrency: b.Concurrency, Runs: b.Runs, CreatedAt: b.CreatedAt, EndedAt: b.EndedAt,
	}
}
