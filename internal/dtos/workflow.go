package dtos

import (
	"time"

	"github.com/open-source-cloud/fuse/internal/failure"
	"github.com/open-source-cloud/fuse/internal/runend"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// UpsertSchemaResponse represents schema upsert response
type UpsertSchemaResponse struct {
	SchemaID string `json:"schemaId" example:"my-workflow-schema"`
	// TelegramWebhook is set when the trigger has (or had) a Telegram webhook (issue #158).
	TelegramWebhook *TelegramWebhookResult `json:"telegramWebhook,omitempty"`
}

// TriggerWorkflowRequest represents the data structure for triggering a workflow
type TriggerWorkflowRequest struct {
	SchemaID       string `json:"schemaID" validate:"required"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	// Environment scopes secret resolution for this execution (ADR-0031). Empty defaults to
	// the engine's configured environment (FUSE_ENVIRONMENT).
	Environment string `json:"environment,omitempty" example:"staging"`
	// Input is passed to the trigger node; downstream edges read it with a flow mapping
	// from the trigger node (for example "variable": "trigger.orderId").
	Input map[string]any `json:"input,omitempty"`
	// Wait is how long to wait for the result, for example "10s". It is capped by SYNC_MAX_WAIT.
	// Without it the reply comes as soon as the workflow is triggered.
	Wait string `json:"wait,omitempty" example:"10s"`
}

// TriggerWorkflowResponse represents trigger workflow response
type TriggerWorkflowResponse struct {
	SchemaID     string `json:"schemaId" example:"my-schema"`
	WorkflowID   string `json:"workflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	Code         string `json:"code" example:"OK"`
	Deduplicated bool   `json:"deduplicated,omitempty" example:"false"`
	Environment  string `json:"environment,omitempty" example:"staging"`
	// Status and what follows are only set when the request has a wait.
	Status string `json:"status,omitempty" example:"finished"`
	// Output is the result of a workflow that finished, or what it answered before it ended.
	Output any `json:"output,omitempty"`
	// Error says why the workflow failed.
	Error string `json:"error,omitempty"`
	// ResultURL is where to read the result later, when it did not come in time.
	ResultURL string `json:"resultUrl,omitempty" example:"/v1/workflows/550e8400-e29b-41d4-a716-446655440000/result"`
}

// WorkflowResultResponse is the result of an execution, or its state while there is none
type WorkflowResultResponse struct {
	SchemaID   string `json:"schemaId" example:"my-schema"`
	WorkflowID string `json:"workflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	Status     string `json:"status" example:"finished"`
	// Output is the result of a workflow that finished, or what it answered before it ended.
	Output any `json:"output,omitempty"`
	// Error says why the workflow failed.
	Error string `json:"error,omitempty"`
	// ResultURL is where to read the result later. It is only set while there is no result.
	ResultURL string `json:"resultUrl,omitempty" example:"/v1/workflows/550e8400-e29b-41d4-a716-446655440000/result"`
}

// AsyncFunctionRequest is the request body for the AsyncFunctionHandler
type AsyncFunctionRequest struct {
	Result workflow.FunctionOutput `json:"result"`
}

// AsyncFunctionResultResponse represents async function result response
type AsyncFunctionResultResponse struct {
	WorkflowID string `json:"workflowID" example:"550e8400-e29b-41d4-a716-446655440000"`
	ExecID     string `json:"execID" example:"exec-123"`
	Code       string `json:"code" example:"OK"`
}

// CancelWorkflowRequest is the request body for the CancelWorkflowHandler
type CancelWorkflowRequest struct {
	Reason string `json:"reason"`
	// SkipUndo leaves what the finished steps did as it is, and stops a workflow that is undoing its
	// steps (ADR-0095).
	SkipUndo bool `json:"skipUndo,omitempty"`
}

// CancelWorkflowResponse represents cancel workflow response
type CancelWorkflowResponse struct {
	WorkflowID  string `json:"workflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	Status      string `json:"status" example:"cancelled"`
	CancelledAt string `json:"cancelledAt" example:"2025-07-28T10:00:00Z"`
}

// GetWorkflowResponse represents get workflow status response
type GetWorkflowResponse struct {
	WorkflowID string `json:"workflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	Status     string `json:"status" example:"finished"`
	// ReplayOf is the execution this one replays, if any.
	ReplayOf string `json:"replayOf,omitempty" example:"660e9500-f39c-52e5-b827-557766551111"`
	// JoinedInto is the execution that ran in the place of this one, which a debounce cancelled.
	JoinedInto string `json:"joinedInto,omitempty" example:"770e9500-f39c-52e5-b827-557766551111"`
	// Metadata is what the runMetadata of the schema keeps of the execution (ADR-0098).
	Metadata map[string]string `json:"metadata,omitempty"`
	// FailureNotices are the notices about the failure of the workflow, when it has any (ADR-0057).
	FailureNotices []FailureNoticeDTO `json:"failureNotices,omitempty"`
	// EndNotices are the notices sent to other systems each time the run ended (ADR-0099).
	EndNotices []EndNoticeDTO `json:"endNotices,omitempty"`
	// AISpend is what the model calls of the run cost so far, when it made any that is not free
	// (ADR-0100). Sub-workflows are runs of their own.
	AISpend *AISpendAmount `json:"aiSpend,omitempty"`
}

// FailureNoticeDTO is a notice that a workflow failed, sent to one destination.
type FailureNoticeDTO struct {
	Channel  string     `json:"channel" example:"email"`
	Status   string     `json:"status" example:"sent"` // pending, sent or failed
	Attempts int        `json:"attempts" example:"1"`
	SentAt   *time.Time `json:"sentAt,omitempty"`
	Error    string     `json:"error,omitempty"`
}

// EndNoticeDTO is a notice that a run ended, sent to one destination.
type EndNoticeDTO struct {
	// ID is the webhook-id header of the notice.
	ID       string     `json:"id" example:"550e8400-e29b-41d4-a716-446655440000-12"`
	Result   string     `json:"result" example:"finished"` // finished, error or cancelled
	Source   string     `json:"source" example:"engine"`   // workflow (onEnd) or engine (RUN_END_NOTIFY)
	Status   string     `json:"status" example:"sent"`     // pending, sent or failed
	Attempts int        `json:"attempts" example:"1"`
	SentAt   *time.Time `json:"sentAt,omitempty"`
	Error    string     `json:"error,omitempty"`
}

// ToEndNotices converts the notices of the endings of a run.
func ToEndNotices(ends []*runend.End) []EndNoticeDTO {
	var out []EndNoticeDTO
	for _, e := range ends {
		for _, n := range e.Notices {
			out = append(out, EndNoticeDTO{
				ID: e.MessageID(), Result: e.State, Source: string(n.Source), Status: string(n.Status),
				Attempts: n.Attempts, SentAt: n.SentAt, Error: n.Error,
			})
		}
	}
	return out
}

// ToFailureNotices converts the notices of a failure. f may be nil.
func ToFailureNotices(f *failure.Failure) []FailureNoticeDTO {
	if f == nil {
		return nil
	}
	out := make([]FailureNoticeDTO, len(f.Notices))
	for i, n := range f.Notices {
		out[i] = FailureNoticeDTO{Channel: n.Channel, Status: string(n.Status), Attempts: n.Attempts, SentAt: n.SentAt, Error: n.Error}
	}
	return out
}

// AwakeableDTO is an awakeable a workflow is waiting on
type AwakeableDTO struct {
	AwakeableID string    `json:"awakeableId" example:"0b0f3c1e-7f55-4f0a-9d8c-2f9a7c1d6e11"`
	WorkflowID  string    `json:"workflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	NodeID      string    `json:"nodeId,omitempty" example:"wait-approval"`
	ExecID      string    `json:"execId"`
	CreatedAt   time.Time `json:"createdAt"`
	// DeadlineAt is left out when the wait has no timeout
	DeadlineAt *time.Time `json:"deadlineAt,omitempty"`
	// Key is what the answer is found by, when the wait has one
	Key string `json:"key,omitempty" example:"order:123"`
	// Filter is the expression that an answer has to pass, when the wait has one
	Filter string `json:"filter,omitempty" example:"data.status == \"paid\""`
	// Confirm is what an agent asks a person about before it does it. Answer with approved true or false in
	// data, and optionally a note that the agent reads
	Confirm map[string]any `json:"confirm,omitempty" swaggertype:"object"`
}

// AwakeableListResponse lists the pending awakeables of a workflow, oldest first
type AwakeableListResponse struct {
	Items []AwakeableDTO `json:"items"`
}

// ResolveAwakeableRequest is the request body for the ResolveAwakeableHandler
type ResolveAwakeableRequest struct {
	Data map[string]any `json:"data"`
}

// ResolveAwakeableResponse represents resolve awakeable response
type ResolveAwakeableResponse struct {
	WorkflowID  string `json:"workflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	AwakeableID string `json:"awakeableId" example:"awk-123"`
	Status      string `json:"status" example:"resolved"`
}

// ResolveByKeyRequest is the request body for the ResolveByKeyHandler
type ResolveByKeyRequest struct {
	// Key is the key that system/wait got, as text or a number
	Key any `json:"key" swaggertype:"string" example:"order:123"`
	// Data is what the wait returns
	Data map[string]any `json:"data"`
	// Environment is the one the workflows run in. Empty means the default of the server
	Environment string `json:"environment,omitempty" example:"production"`
	// All resolves every wait for the key, and not only the one that began last
	All bool `json:"all,omitempty"`
	// IdempotencyKey makes a repeated request answer the same waits, and no other
	IdempotencyKey string `json:"idempotencyKey,omitempty" example:"message-987"`
}

// ResolveByKeyResponse lists what a ResolveByKeyRequest resolved
type ResolveByKeyResponse struct {
	Items []ResolveAwakeableResponse `json:"items"`
}

// RetryNodeRequest is the request body for retrying a specific failed node
type RetryNodeRequest struct {
	ExecID string `json:"execId" validate:"required"`
}

// RetryNodeResponse represents retry node response
type RetryNodeResponse struct {
	WorkflowID string `json:"workflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	ExecID     string `json:"execId" example:"exec-123"`
	Status     string `json:"status" example:"accepted"`
}

// RetryWorkflowRequest is the request body for retrying an entire workflow
type RetryWorkflowRequest struct {
	// Strategy: "from-scratch" or "from-failed" (default: "from-failed")
	Strategy string `json:"strategy,omitempty" example:"from-failed"`
	// ExecID: optional specific failed exec to retry (only for from-failed strategy)
	ExecID string `json:"execId,omitempty"`
}

// RetryWorkflowResponse represents retry workflow response
type RetryWorkflowResponse struct {
	OriginalWorkflowID string `json:"originalWorkflowId" example:"550e8400-e29b-41d4-a716-446655440000"`
	NewWorkflowID      string `json:"newWorkflowId,omitempty" example:"660e9500-f39c-52e5-b827-557766551111"`
	Status             string `json:"status" example:"accepted"`
}
