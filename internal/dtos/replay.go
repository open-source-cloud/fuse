package dtos

import "time"

// ReplayOptions says which steps of an execution run again (ADR-0080)
type ReplayOptions struct {
	// FromNode is the step to start from. Empty starts from the trigger.
	FromNode string `json:"fromNode,omitempty" example:"calculate-tax"`
	// FromFailed starts from the steps that failed. It cannot go with fromNode or input.
	FromFailed bool `json:"fromFailed,omitempty"`
	// Input replaces fields of the input of the step the replay starts from
	Input map[string]any `json:"input,omitempty"`
	// KeepResults are steps after the start that keep their saved result instead of running again
	KeepResults []string `json:"keepResults,omitempty" example:"send-email"`
	// Version of the schema to run on: "active" (default), "original" or a number
	Version string `json:"version,omitempty" example:"active"`
}

// ReplayWorkflowRequest is the request body for replaying one execution
type ReplayWorkflowRequest struct {
	ReplayOptions
	// DryRun answers with the steps that would run again, without starting anything
	DryRun         bool   `json:"dryRun,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// ReplayWorkflowResponse describes a replay
type ReplayWorkflowResponse struct {
	// WorkflowID is the new execution. It is left out of a dry run.
	WorkflowID       string `json:"workflowId,omitempty" example:"660e9500-f39c-52e5-b827-557766551111"`
	SourceWorkflowID string `json:"sourceWorkflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	SchemaID         string `json:"schemaId,omitempty" example:"my-schema"`
	// Version is left out when the schema has no saved versions
	Version     int    `json:"version,omitempty" example:"3"`
	Environment string `json:"environment,omitempty" example:"default"`
	// Start are the steps the replay starts from
	Start []string `json:"start,omitempty"`
	// Reused are the steps whose saved results are used
	Reused []string `json:"reused,omitempty"`
	// Run are the steps that can run again, with their effects
	Run          []string `json:"run,omitempty"`
	DryRun       bool     `json:"dryRun,omitempty"`
	Deduplicated bool     `json:"deduplicated,omitempty"`
}

// CreateReplayBatchRequest is the request body for replaying many executions of a schema. They are
// chosen by workflowIds, or by status, from and to.
type CreateReplayBatchRequest struct {
	ReplayOptions
	SchemaID    string   `json:"schemaId" validate:"required" example:"my-schema"`
	WorkflowIDs []string `json:"workflowIds,omitempty"`
	// Status is finished, error or cancelled. Empty is any of them.
	Status string `json:"status,omitempty" example:"error"`
	// From and To bound the time the executions were created
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
	// DryRun answers with the executions that would be replayed, without starting anything
	DryRun         bool   `json:"dryRun,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// CreateReplayBatchResponse describes a new batch of replays
type CreateReplayBatchResponse struct {
	// BatchID is left out of a dry run
	BatchID string `json:"batchId,omitempty" example:"770e8400-e29b-41d4-a716-446655440000"`
	// Selected is how many executions the batch has
	Selected int `json:"selected" example:"120"`
	// WorkflowIDs are the first executions selected. Only in a dry run.
	WorkflowIDs  []string `json:"workflowIds,omitempty"`
	Version      int      `json:"version,omitempty" example:"3"`
	DryRun       bool     `json:"dryRun,omitempty"`
	Deduplicated bool     `json:"deduplicated,omitempty"`
}

// ReplayBatchCounts is how many executions of a batch are in each state
type ReplayBatchCounts struct {
	// Pending did not start yet
	Pending   int `json:"pending"`
	Running   int `json:"running"`
	Finished  int `json:"finished"`
	Failed    int `json:"failed"`
	Cancelled int `json:"cancelled"`
	// Skipped could not be replayed. Each item has the reason.
	Skipped int `json:"skipped"`
	// NotStarted were still pending when the batch was cancelled
	NotStarted int `json:"notStarted"`
	// Deleted replays ended and were deleted after their retention period
	Deleted int `json:"deleted"`
}

// ReplayBatchItem is one execution of a batch
type ReplayBatchItem struct {
	Position         int    `json:"position" example:"1"`
	SourceWorkflowID string `json:"sourceWorkflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	// WorkflowID is the replay, once it started
	WorkflowID string `json:"workflowId,omitempty" example:"660e9500-f39c-52e5-b827-557766551111"`
	// Status is pending, running, finished, failed, cancelled, skipped, notStarted or deleted
	Status string `json:"status" example:"finished"`
	Reason string `json:"reason,omitempty"`
}

// ReplayBatchResponse is a batch of replays and a page of its executions
type ReplayBatchResponse struct {
	BatchID  string `json:"batchId" example:"770e8400-e29b-41d4-a716-446655440000"`
	SchemaID string `json:"schemaId" example:"my-schema"`
	// State is running, finished or cancelled
	State   string            `json:"state" example:"running"`
	Options ReplayOptions     `json:"options"`
	Counts  ReplayBatchCounts `json:"counts"`
	Items   []ReplayBatchItem `json:"items"`
	// NextAfter is the value of after for the next page. It is left out of the last page.
	NextAfter int        `json:"nextAfter,omitempty" example:"100"`
	CreatedAt time.Time  `json:"createdAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// CancelReplayBatchResponse is the state of a batch after a request to cancel it
type CancelReplayBatchResponse struct {
	BatchID string `json:"batchId" example:"770e8400-e29b-41d4-a716-446655440000"`
	State   string `json:"state" example:"cancelled"`
}
