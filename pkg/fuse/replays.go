package fuse

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Versions of the schema for ReplayOptions. A number, as a string, picks one version.
const (
	ReplayVersionActive   = "active"
	ReplayVersionOriginal = "original"
)

// ReplayOptions says which steps of an execution run again (ADR-0080).
type ReplayOptions struct {
	// FromNode is the step to start from. Empty starts from the trigger.
	FromNode string `json:"fromNode,omitempty"`
	// FromFailed starts from the steps that failed. It cannot go with fromNode or input.
	FromFailed bool `json:"fromFailed,omitempty"`
	// Input replaces fields of the input of the step the replay starts from
	Input map[string]any `json:"input,omitempty"`
	// KeepResults are steps after the start that keep their saved result instead of running again
	KeepResults []string `json:"keepResults,omitempty"`
	// Version of the schema to run on: "active" (default), "original" or a number
	Version string `json:"version,omitempty"`
}

// ReplayWorkflowRequest says how to replay one execution.
type ReplayWorkflowRequest struct {
	ReplayOptions
	// DryRun answers with the steps that would run again, without starting anything
	DryRun         bool   `json:"dryRun,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// ReplayWorkflowResponse describes a replay.
type ReplayWorkflowResponse struct {
	// WorkflowID is the new execution. It is left out of a dry run.
	WorkflowID       string `json:"workflowId,omitempty"`
	SourceWorkflowID string `json:"sourceWorkflowId"`
	SchemaID         string `json:"schemaId,omitempty"`
	// Version is left out when the schema has no saved versions
	Version     int    `json:"version,omitempty"`
	Environment string `json:"environment,omitempty"`
	// Start are the steps the replay starts from
	Start []string `json:"start,omitempty"`
	// Reused are the steps whose saved results are used
	Reused []string `json:"reused,omitempty"`
	// Run are the steps that can run again, with their effects
	Run          []string `json:"run,omitempty"`
	DryRun       bool     `json:"dryRun,omitempty"`
	Deduplicated bool     `json:"deduplicated,omitempty"`
}

// ReplayBatchRequest says how to replay many executions of a schema. They are
// chosen by workflowIds, or by status, from and to.
type ReplayBatchRequest struct {
	ReplayOptions
	SchemaID    string   `json:"schemaId"`
	WorkflowIDs []string `json:"workflowIds,omitempty"`
	// Status is finished, error or cancelled. Empty is any of them.
	Status string `json:"status,omitempty"`
	// From and To bound the time the executions were created
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
	// DryRun answers with the executions that would be replayed, without starting anything
	DryRun         bool   `json:"dryRun,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// ReplayBatchCreated describes a new batch of replays.
type ReplayBatchCreated struct {
	// BatchID is left out of a dry run
	BatchID string `json:"batchId,omitempty"`
	// Selected is how many executions the batch has
	Selected int `json:"selected"`
	// WorkflowIDs are the first executions selected. Only in a dry run.
	WorkflowIDs  []string `json:"workflowIds,omitempty"`
	Version      int      `json:"version,omitempty"`
	DryRun       bool     `json:"dryRun,omitempty"`
	Deduplicated bool     `json:"deduplicated,omitempty"`
}

// ReplayBatchCounts is how many executions of a batch are in each state.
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

// ReplayBatchItem is one execution of a batch.
type ReplayBatchItem struct {
	Position         int    `json:"position"`
	SourceWorkflowID string `json:"sourceWorkflowId"`
	// WorkflowID is the replay, once it started
	WorkflowID string `json:"workflowId,omitempty"`
	// Status is pending, running, finished, failed, cancelled, skipped, notStarted or deleted
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// ReplayBatch is a batch of replays and a page of its executions.
type ReplayBatch struct {
	BatchID  string `json:"batchId"`
	SchemaID string `json:"schemaId"`
	// State is running, finished or cancelled
	State   string            `json:"state"`
	Options ReplayOptions     `json:"options"`
	Counts  ReplayBatchCounts `json:"counts"`
	Items   []ReplayBatchItem `json:"items"`
	// NextAfter is the value of after for the next page. It is left out of the last page.
	NextAfter int        `json:"nextAfter,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// ReplayBatchState is the state of a batch after a request to cancel it.
type ReplayBatchState struct {
	BatchID string `json:"batchId"`
	State   string `json:"state"`
}

// ReplayWorkflow runs an ended execution again as a new one, from any step
// (POST /v1/workflows/{workflowID}/replay).
func (c *Client) ReplayWorkflow(ctx context.Context, workflowID string, req ReplayWorkflowRequest) (*ReplayWorkflowResponse, error) {
	var out ReplayWorkflowResponse
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "workflows", workflowID, "replay"), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateReplayBatch replays many executions of a schema (POST /v1/replays).
func (c *Client) CreateReplayBatch(ctx context.Context, req ReplayBatchRequest) (*ReplayBatchCreated, error) {
	var out ReplayBatchCreated
	if err := c.do(ctx, http.MethodPost, "/v1/replays", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetReplayBatch returns the progress of a batch and a page of its executions, the ones after a
// position. Start with 0 and go on with NextAfter (GET /v1/replays/{batchID}).
func (c *Client) GetReplayBatch(ctx context.Context, batchID string, after int) (*ReplayBatch, error) {
	q := url.Values{}
	setInt(q, "after", after)
	var out ReplayBatch
	if err := c.do(ctx, http.MethodGet, pathEscape("v1", "replays", batchID), q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CancelReplayBatch stops a batch from starting more replays. The ones that already run go on
// (POST /v1/replays/{batchID}/cancel).
func (c *Client) CancelReplayBatch(ctx context.Context, batchID string) (*ReplayBatchState, error) {
	var out ReplayBatchState
	if err := c.do(ctx, http.MethodPost, pathEscape("v1", "replays", batchID, "cancel"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
