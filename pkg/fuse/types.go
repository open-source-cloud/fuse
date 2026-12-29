package fuse

import (
	"encoding/json"
	"time"
)

// Workflow states reported by GetWorkflow and the execution list.
const (
	StateUntriggered = "untriggered"
	StateRunning     = "running"
	StateSleeping    = "sleeping"
	StateFinished    = "finished"
	StateError       = "error"
	StateCancelled   = "cancelled"
)

// IsTerminalState reports whether a workflow in state will not change any more on its own.
func IsTerminalState(state string) bool {
	return state == StateFinished || state == StateError || state == StateCancelled
}

// Retry strategies for RetryWorkflow.
const (
	RetryFromFailed  = "from-failed"
	RetryFromScratch = "from-scratch"
)

// Function output statuses for SendAsyncResult.
const (
	OutputSuccess = "success"
	OutputError   = "error"
)

// TriggerWorkflowRequest starts a workflow from a schema.
type TriggerWorkflowRequest struct {
	SchemaID string `json:"schemaID"`
	// IdempotencyKey makes retries of the same trigger return the first workflow ID.
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	// Environment scopes secret resolution; empty uses the engine default.
	Environment string `json:"environment,omitempty"`
	// Input is passed to the trigger node; edges read it with a flow mapping from that node.
	Input map[string]any `json:"input,omitempty"`
	// Wait is how long to wait for the result, for example "10s". The engine caps it. Without it
	// the reply comes as soon as the workflow is triggered.
	Wait string `json:"wait,omitempty"`
}

// TriggerWorkflowResponse is the result of a trigger (HTTP or webhook).
type TriggerWorkflowResponse struct {
	SchemaID     string `json:"schemaId"`
	WorkflowID   string `json:"workflowId"`
	Code         string `json:"code"`
	Deduplicated bool   `json:"deduplicated,omitempty"`
	Environment  string `json:"environment,omitempty"`
	// Status and what follows are only set when the request has a Wait. ResultURL is set when the
	// result did not come in time; read it later with GetWorkflowResult.
	Status    string `json:"status,omitempty"`
	Output    any    `json:"output,omitempty"`
	Error     string `json:"error,omitempty"`
	ResultURL string `json:"resultUrl,omitempty"`
}

// WorkflowResult is the result of an execution, or its state while there is none.
type WorkflowResult struct {
	SchemaID   string `json:"schemaId"`
	WorkflowID string `json:"workflowId"`
	Status     string `json:"status"`
	Output     any    `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
	// ResultURL is only set while there is no result.
	ResultURL string `json:"resultUrl,omitempty"`
}

// WorkflowStatus is the current state of one workflow execution.
type WorkflowStatus struct {
	WorkflowID string `json:"workflowId"`
	Status     string `json:"status"`
	// ReplayOf is the execution this one replays, if any.
	ReplayOf string `json:"replayOf,omitempty"`
	// JoinedInto is the execution that ran in the place of this one, which a debounce cancelled.
	JoinedInto string `json:"joinedInto,omitempty"`
	// Metadata is what Schema.RunMetadata keeps of the execution.
	Metadata map[string]string `json:"metadata,omitempty"`
	// FailureNotices are the notices about the failure of the workflow, when it has any.
	FailureNotices []FailureNotice `json:"failureNotices,omitempty"`
	// EndNotices are the notices sent to other systems each time the run ended.
	EndNotices []EndNotice `json:"endNotices,omitempty"`
	// AISpend is what the model calls of the execution cost so far. Nil when it made none that costs.
	AISpend *AISpendAmount `json:"aiSpend,omitempty"`
}

// AISpendAmount is what model calls cost.
type AISpendAmount struct {
	CostUSD float64 `json:"costUsd"`
	// UnpricedCalls counts the calls whose cost is unknown, which are not in CostUSD.
	UnpricedCalls int64 `json:"unpricedCalls"`
}

// AISpendOptions says what AISpend adds up. Zero values are left out.
type AISpendOptions struct {
	// From and To are the first and the last day, in UTC, such as "2026-12-31". The default is this
	// month until today.
	From, To string
	// GroupBy is "schema" (default), "day" or "meta.NAME" for a value of Schema.RunMetadata.
	GroupBy  string
	SchemaID string
	// MetadataName and MetadataValue leave only the executions with this value.
	MetadataName, MetadataValue string
	Limit                       int
}

// AISpendReport is what the AI nodes cost in a period.
type AISpendReport struct {
	From    string `json:"from"`
	To      string `json:"to"`
	GroupBy string `json:"groupBy"`
	// Total also has the executions without the value of GroupBy.
	Total AISpendAmount `json:"total"`
	Items []AISpendItem `json:"items"`
	// More tells that there are more items than the limit.
	More bool `json:"more"`
}

// AISpendItem is one line of AISpendReport. Key is a schema id, a day or a value.
type AISpendItem struct {
	Key string `json:"key"`
	AISpendAmount
}

// EndNotice is a notice that a run ended, sent to one destination.
type EndNotice struct {
	ID       string     `json:"id"`     // the webhook-id header of the notice
	Result   string     `json:"result"` // finished, error or cancelled
	Source   string     `json:"source"` // workflow or engine
	Status   string     `json:"status"` // pending, sent or failed
	Attempts int        `json:"attempts"`
	SentAt   *time.Time `json:"sentAt,omitempty"`
	Error    string     `json:"error,omitempty"`
}

// FailureNotice is a notice that a workflow failed, sent to one destination.
type FailureNotice struct {
	Channel  string     `json:"channel"` // email, telegram, whatsapp or webhook
	Status   string     `json:"status"`  // pending, sent or failed
	Attempts int        `json:"attempts"`
	SentAt   *time.Time `json:"sentAt,omitempty"`
	Error    string     `json:"error,omitempty"`
}

// CancelWorkflowResponse is the result of CancelWorkflow.
type CancelWorkflowResponse struct {
	WorkflowID  string `json:"workflowId"`
	Status      string `json:"status"`
	CancelledAt string `json:"cancelledAt"`
}

// RetryWorkflowRequest picks how to retry a workflow. Empty fields use the engine defaults
// (strategy "from-failed").
type RetryWorkflowRequest struct {
	Strategy string `json:"strategy,omitempty"`
	ExecID   string `json:"execId,omitempty"`
}

// RetryWorkflowResponse is the result of RetryWorkflow.
type RetryWorkflowResponse struct {
	OriginalWorkflowID string `json:"originalWorkflowId"`
	NewWorkflowID      string `json:"newWorkflowId,omitempty"`
	Status             string `json:"status"`
}

// RetryNodeResponse is the result of RetryNode.
type RetryNodeResponse struct {
	WorkflowID string `json:"workflowId"`
	ExecID     string `json:"execId"`
	Status     string `json:"status"`
}

// FunctionOutput is the result of a function, as sent back for async functions.
type FunctionOutput struct {
	Status string         `json:"status"`
	Data   map[string]any `json:"data"`
}

// AsyncResultResponse is the result of SendAsyncResult.
type AsyncResultResponse struct {
	WorkflowID string `json:"workflowID"`
	ExecID     string `json:"execID"`
	Code       string `json:"code"`
}

// Awakeable is something a workflow waits on until ResolveAwakeable is called with its ID.
type Awakeable struct {
	AwakeableID string    `json:"awakeableId"`
	WorkflowID  string    `json:"workflowId"`
	NodeID      string    `json:"nodeId,omitempty"`
	ExecID      string    `json:"execId"`
	CreatedAt   time.Time `json:"createdAt"`
	// DeadlineAt is nil when the wait has no timeout.
	DeadlineAt *time.Time `json:"deadlineAt,omitempty"`
	// Key and Filter are the ones of the system/wait node, empty when it has none.
	Key    string `json:"key,omitempty"`
	Filter string `json:"filter,omitempty"`
	// Confirm is what an agent asks a person about before it does it: tool, function and arguments. Answer with
	// approved, true or false, and optionally a note.
	Confirm map[string]any `json:"confirm,omitempty"`
}

// AwakeableList is the result of ListAwakeables.
type AwakeableList struct {
	Items []Awakeable `json:"items"`
}

// ResolveAwakeableResponse is the result of ResolveAwakeable.
type ResolveAwakeableResponse struct {
	WorkflowID  string `json:"workflowId"`
	AwakeableID string `json:"awakeableId"`
	Status      string `json:"status"`
}

// ResolveByKeyRequest gives Data to the workflow that waits for Key.
type ResolveByKeyRequest struct {
	// Key is text or a number.
	Key  any            `json:"key"`
	Data map[string]any `json:"data"`
	// Environment is the one the workflow runs in. Empty means the default of the server.
	Environment string `json:"environment,omitempty"`
	// All answers every workflow that waits for the key, not only the one that began to wait last.
	All bool `json:"all,omitempty"`
	// IdempotencyKey makes a repeated request answer the same workflows, and no other.
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// ResolveByKeyResponse is the result of ResolveByKey.
type ResolveByKeyResponse struct {
	Items []ResolveAwakeableResponse `json:"items"`
}

// ListExecutionsOptions filters ListExecutions. Zero values are left out.
type ListExecutionsOptions struct {
	Page   int
	Size   int
	Status string
	From   time.Time
	To     time.Time
	// Environment lists only the executions of one environment.
	Environment string
	// Error lists only failed executions whose error has this text.
	Error string
	// ParentID lists only the executions that this one started, as sub-workflows or by asking another agent.
	ParentID string
	// Metadata lists only the executions with all of these values of Schema.RunMetadata, by name.
	Metadata map[string]string
}

// ListWorkflowsOptions filters ListWorkflows. Zero values are left out.
type ListWorkflowsOptions struct {
	SchemaID string
	ListExecutionsOptions
}

// ExecutionList is one page of workflow executions, newest first.
type ExecutionList struct {
	Items    []ExecutionSummary `json:"items"`
	Total    int                `json:"total"`
	Page     int                `json:"page"`
	Size     int                `json:"size"`
	LastPage int                `json:"lastPage"`
}

// ExecutionSummary is one row of ExecutionList.
type ExecutionSummary struct {
	WorkflowID  string `json:"workflowId"`
	SchemaID    string `json:"schemaId"`
	State       string `json:"state"`
	Environment string `json:"environment"`
	// Error is the start of why the execution failed. The trace has all of it.
	Error string `json:"error,omitempty"`
	// Metadata is what Schema.RunMetadata keeps of the execution.
	Metadata  map[string]string `json:"metadata,omitempty"`
	CreatedAt time.Time         `json:"createdAt"`
	UpdatedAt time.Time         `json:"updatedAt"`
}

// ApprovalList holds the human approvals of a workflow, oldest first.
type ApprovalList struct {
	Approvals []Approval `json:"approvals"`
}

// Approval is one request a workflow made to people. The first answer decides it.
type Approval struct {
	ID         string              `json:"id"`
	ExecID     string              `json:"execId"`
	Title      string              `json:"title"`
	Status     string              `json:"status"` // pending, approved, rejected or expired
	CreatedAt  time.Time           `json:"createdAt"`
	ExpiresAt  time.Time           `json:"expiresAt"`
	DecidedAt  *time.Time          `json:"decidedAt,omitempty"`
	DecidedBy  string              `json:"decidedBy,omitempty"`
	Comment    string              `json:"comment,omitempty"`
	Recipients []ApprovalRecipient `json:"recipients"`
}

// ApprovalRecipient is a person asked and whether the message to them was sent.
type ApprovalRecipient struct {
	Channel    string     `json:"channel"` // email or whatsapp
	Address    string     `json:"address"`
	Name       string     `json:"name,omitempty"`
	NotifiedAt *time.Time `json:"notifiedAt,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// ExecutionTrace is the full trace of one workflow execution.
type ExecutionTrace struct {
	WorkflowID  string      `json:"workflowId"`
	SchemaID    string      `json:"schemaId"`
	Status      string      `json:"status"`
	TriggeredAt time.Time   `json:"triggeredAt"`
	CompletedAt *time.Time  `json:"completedAt,omitempty"`
	Duration    *string     `json:"duration,omitempty"`
	Steps       []TraceStep `json:"steps"`
	Error       *string     `json:"error,omitempty"`
}

// TraceStep is one node execution inside an ExecutionTrace.
type TraceStep struct {
	ExecID         string          `json:"execId"`
	ThreadID       uint16          `json:"threadId"`
	FunctionNodeID string          `json:"functionNodeId"`
	StartedAt      time.Time       `json:"startedAt"`
	CompletedAt    *time.Time      `json:"completedAt,omitempty"`
	Duration       *string         `json:"duration,omitempty"`
	Input          map[string]any  `json:"input,omitempty"`
	Output         *FunctionOutput `json:"output,omitempty"`
	Status         string          `json:"status"`
	Attempt        int             `json:"attempt"`
	Error          *string         `json:"error,omitempty"`
	Undo           *StepUndo       `json:"undo,omitempty"`
}

// StepUndo says how a step was undone. Status is "running", "undone", "failed", "unknown" (nobody knows
// if the step did its work, so it was left alone) or "stopped" (the undoing was cancelled).
type StepUndo struct {
	ExecID      string          `json:"execId,omitempty"`
	Function    string          `json:"function"`
	Status      string          `json:"status"`
	StartedAt   time.Time       `json:"startedAt"`
	CompletedAt *time.Time      `json:"completedAt,omitempty"`
	Duration    *string         `json:"duration,omitempty"`
	Attempt     int             `json:"attempt"`
	Input       map[string]any  `json:"input,omitempty"`
	Output      *FunctionOutput `json:"output,omitempty"`
	Error       *string         `json:"error,omitempty"`
}

// ListTracesOptions filters ListSchemaTraces. Zero values are left out.
type ListTracesOptions struct {
	Limit  int
	Offset int
	Status string
	Since  time.Time
}

// TraceList is one page of traces of a schema.
type TraceList struct {
	Traces []ExecutionTrace `json:"traces"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

// ExecutionSnapshot is a UI-ready view of one workflow execution.
type ExecutionSnapshot struct {
	SchemaVersion     int               `json:"schemaVersion"`
	WorkflowID        string            `json:"workflowId"`
	SchemaID          string            `json:"schemaId"`
	Status            string            `json:"status"`
	StartedAt         *time.Time        `json:"startedAt,omitempty"`
	FinishedAt        *time.Time        `json:"finishedAt,omitempty"`
	Error             *string           `json:"error,omitempty"`
	Threads           []SnapshotThread  `json:"threads"`
	NodeRuns          []SnapshotNodeRun `json:"nodeRuns"`
	AggregatedOutputs map[string]any    `json:"aggregatedOutputs"`
	Timeline          []SnapshotEvent   `json:"timeline"`
	// DataOmitted is true when the inputs and outputs were left out because the request asked for it.
	DataOmitted bool `json:"dataOmitted,omitempty"`
}

// SnapshotThread is the state of one execution thread.
type SnapshotThread struct {
	ThreadID      uint16   `json:"threadId"`
	ParentThreads []uint16 `json:"parentThreads,omitempty"`
	State         string   `json:"state"`
	LastExecID    string   `json:"lastExecId,omitempty"`
}

// SnapshotNodeRun is one attempt of one node.
type SnapshotNodeRun struct {
	ExecID               string         `json:"execId"`
	NodeID               string         `json:"nodeId"`
	ThreadID             uint16         `json:"threadId"`
	Input                map[string]any `json:"input,omitempty"`
	Output               map[string]any `json:"output,omitempty"`
	Status               string         `json:"status"`
	StartedAt            *time.Time     `json:"startedAt,omitempty"`
	FinishedAt           *time.Time     `json:"finishedAt,omitempty"`
	RetryAttempt         int            `json:"retryAttempt,omitempty"`
	PreviousExecID       string         `json:"previousExecId,omitempty"`
	JournalSequenceStart uint64         `json:"journalSequenceStart,omitempty"`
	JournalSequenceEnd   uint64         `json:"journalSequenceEnd,omitempty"`
}

// SnapshotEvent is one event of the execution timeline.
type SnapshotEvent struct {
	Sequence  uint64    `json:"sequence"`
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	ThreadID  uint16    `json:"threadId,omitempty"`
	ExecID    string    `json:"execId,omitempty"`
	NodeID    string    `json:"nodeId,omitempty"`
}

// Pagination is the page metadata of list responses.
type Pagination struct {
	Total int `json:"total"`
	Page  int `json:"page"`
	Size  int `json:"size"`
}

// SchemaSummary is one row of SchemaList.
type SchemaSummary struct {
	SchemaID string `json:"schemaID"`
	Name     string `json:"name"`
	SchemaState
}

// SchemaState says whether a workflow is turned on.
type SchemaState struct {
	Enabled       bool       `json:"enabled"`
	DisabledAt    *time.Time `json:"disabledAt,omitempty"`
	DisableReason string     `json:"disableReason,omitempty"`
}

// SchemaStateResponse is the result of DisableSchema and EnableSchema.
type SchemaStateResponse struct {
	SchemaID string `json:"schemaId"`
	SchemaState
	// UsedBy are the workflows that start this one. Their step fails while it is turned off.
	UsedBy          []string               `json:"usedBy"`
	TelegramWebhook *TelegramWebhookResult `json:"telegramWebhook,omitempty"`
}

// DeleteSchemaResponse is the result of DeleteSchema.
type DeleteSchemaResponse struct {
	SchemaID        string                 `json:"schemaId"`
	TelegramWebhook *TelegramWebhookResult `json:"telegramWebhook,omitempty"`
}

// SchemaList is the list of schemas.
type SchemaList struct {
	Metadata Pagination      `json:"metadata"`
	Items    []SchemaSummary `json:"items"`
}

// UpsertSchemaResponse is the result of UpsertSchema.
type UpsertSchemaResponse struct {
	SchemaID        string                 `json:"schemaId"`
	TelegramWebhook *TelegramWebhookResult `json:"telegramWebhook,omitempty"`
}

// Severities of a SchemaProblem.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// ValidateSchemaResponse is the result of ValidateSchema. Valid is true when a save would accept
// the schema; Problems can still hold warnings.
type ValidateSchemaResponse struct {
	SchemaID string          `json:"schemaId"`
	Valid    bool            `json:"valid"`
	Problems []SchemaProblem `json:"problems"`
}

// SchemaProblem is one thing wrong with a schema. Path is its place in the JSON, for example
// "edges[0].input[1].mapTo". Severity is one of the Severity* constants: an error makes a save
// fail, a warning is accepted but the workflow will not run as written.
type SchemaProblem struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Path     string `json:"path"`
	Node     string `json:"node,omitempty"`
	Edge     string `json:"edge,omitempty"`
	Message  string `json:"message"`
}

// TelegramWebhookResult says what the engine did with a Telegram bot's webhook after a save or
// an activation: Action is set, deleted or failed (with Error). The schema is saved either way.
type TelegramWebhookResult struct {
	Action string `json:"action"`
	URL    string `json:"url,omitempty"`
	Error  string `json:"error,omitempty"`
}

// SchemaVersionSummary is one row of SchemaVersionList.
type SchemaVersionSummary struct {
	Version   int       `json:"version"`
	IsActive  bool      `json:"isActive"`
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy,omitempty"`
	Comment   string    `json:"comment,omitempty"`
}

// SchemaVersionList lists the versions of one schema.
type SchemaVersionList struct {
	SchemaID      string                 `json:"schemaId"`
	ActiveVersion int                    `json:"activeVersion"`
	LatestVersion int                    `json:"latestVersion"`
	Versions      []SchemaVersionSummary `json:"versions"`
}

// SchemaVersion is one stored version of a schema, with its body.
type SchemaVersion struct {
	SchemaID  string    `json:"schemaId"`
	Version   int       `json:"version"`
	Schema    Schema    `json:"schema"`
	IsActive  bool      `json:"isActive"`
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy,omitempty"`
	Comment   string    `json:"comment,omitempty"`
}

// ActivateVersionResponse is the result of ActivateSchemaVersion.
type ActivateVersionResponse struct {
	SchemaID        string                 `json:"schemaId"`
	ActiveVersion   int                    `json:"activeVersion"`
	PreviousVersion int                    `json:"previousVersion"`
	TelegramWebhook *TelegramWebhookResult `json:"telegramWebhook,omitempty"`
}

// RollbackSchemaRequest restores an earlier version as a new version.
type RollbackSchemaRequest struct {
	Version int    `json:"version"`
	Comment string `json:"comment,omitempty"`
}

// RollbackSchemaResponse is the result of RollbackSchema.
type RollbackSchemaResponse struct {
	SchemaID     string `json:"schemaId"`
	NewVersion   int    `json:"newVersion"`
	RestoredFrom int    `json:"restoredFrom"`
}

// Package is a set of functions that nodes can reference.
type Package struct {
	ID string `json:"id"`
	// Endpoint is the base URL of the worker that runs the functions with transport "http".
	Endpoint  string            `json:"endpoint,omitempty"`
	Functions []Function        `json:"functions"`
	Tags      map[string]string `json:"tags,omitempty"`
}

// Function is one function of a Package.
type Function struct {
	ID       string            `json:"id"`
	Metadata FunctionMetadata  `json:"metadata"`
	Tags     map[string]string `json:"tags,omitempty"`
}

// FunctionMetadata describes how a function is called and what it takes and returns.
type FunctionMetadata struct {
	Transport string         `json:"transport"`
	Input     InputMetadata  `json:"input"`
	Output    OutputMetadata `json:"output,omitempty"`
	// HTTP is the request a "rest" function sends, for packages imported from OpenAPI.
	HTTP *HTTPOperation `json:"http,omitempty"`
	// Repeatable says that running the function twice with the same input does no more than running
	// it once, so an agent may run it again when a restart cut it off.
	Repeatable bool `json:"repeatable,omitempty"`
}

// HTTPOperation describes the API call of a "rest" function and which input fills each part.
type HTTPOperation struct {
	BaseURL    string           `json:"baseUrl,omitempty"`
	Method     string           `json:"method"`
	Path       string           `json:"path"`
	Parameters []HTTPParameter  `json:"parameters,omitempty"`
	Body       *HTTPRequestBody `json:"body,omitempty"`
	Auth       []HTTPAuth       `json:"auth,omitempty"`
}

// HTTPParameter maps the input Input to the request parameter Name in In (path, query, header or cookie).
type HTTPParameter struct {
	Input   string `json:"input"`
	Name    string `json:"name"`
	In      string `json:"in"`
	Explode bool   `json:"explode,omitempty"`
}

// HTTPRequestBody is the request body: the whole of input Input, or one property per field.
type HTTPRequestBody struct {
	ContentType string          `json:"contentType"`
	Input       string          `json:"input,omitempty"`
	Fields      []HTTPBodyField `json:"fields,omitempty"`
	// File is true when Input is a file: a file key, or an object with file, content or contentBase64.
	File bool `json:"file,omitempty"`
}

// HTTPBodyField maps the input Input to the body property Name. File is true for a file part.
type HTTPBodyField struct {
	Input string `json:"input"`
	Name  string `json:"name"`
	File  bool   `json:"file,omitempty"`
}

// HTTPAuth sends the input Input as a credential: bearer, basic, apiKey (placed by In and Name) or
// oauth2ClientCredentials (traded for an access token at TokenURL).
type HTTPAuth struct {
	Input    string   `json:"input"`
	Scheme   string   `json:"scheme"`
	In       string   `json:"in,omitempty"`
	Name     string   `json:"name,omitempty"`
	TokenURL string   `json:"tokenUrl,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
}

// ImportOpenAPIRequest asks the engine to turn an OpenAPI 3.x document into a package. Set Spec
// (a JSON object, or a JSON string holding JSON or YAML) or SpecURL.
type ImportOpenAPIRequest struct {
	Spec       json.RawMessage `json:"spec,omitempty"`
	SpecURL    string          `json:"specUrl,omitempty"`
	PackageID  string          `json:"packageId,omitempty"`
	BaseURL    string          `json:"baseUrl,omitempty"`
	Operations []string        `json:"operations,omitempty"`
	DryRun     bool            `json:"dryRun,omitempty"`
}

// ImportOpenAPIResponse is the converted package and the operations left out of it.
type ImportOpenAPIResponse struct {
	Message string             `json:"message"`
	Saved   bool               `json:"saved"`
	Package Package            `json:"package"`
	Skipped []SkippedOperation `json:"skipped"`
}

// SkippedOperation is an operation that could not be converted, and why.
type SkippedOperation struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// InputMetadata describes the inputs of a function.
type InputMetadata struct {
	CustomParameters bool        `json:"customParameters"`
	Parameters       []Parameter `json:"parameters"`
}

// OutputMetadata describes the outputs of a function.
type OutputMetadata struct {
	Parameters             []Parameter `json:"parameters"`
	ConditionalOutput      bool        `json:"conditionalOutput"`
	ConditionalOutputField string      `json:"conditionalOutputField,omitempty"`
}

// Parameter is one input or output field of a function.
type Parameter struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Required    bool     `json:"required"`
	Validations []string `json:"validations,omitempty"`
	Default     any      `json:"default,omitempty"`
}

// PackageList is the list of packages.
type PackageList struct {
	Metadata Pagination `json:"metadata"`
	Items    []Package  `json:"items"`
}

// RegisterPackageResponse is the result of RegisterPackage.
type RegisterPackageResponse struct {
	Message   string `json:"message"`
	PackageID string `json:"packageId"`
}

// DeletePackageResponse is the result of DeletePackage.
type DeletePackageResponse struct {
	PackageID string `json:"packageId"`
}

// Environment scopes secrets and credentials (for example "staging" or "production").
type Environment struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// EnvironmentList is the list of environments.
type EnvironmentList struct {
	Items []Environment `json:"items"`
}

// UpsertEnvironmentResponse is the result of UpsertEnvironment.
type UpsertEnvironmentResponse struct {
	Message     string `json:"message"`
	Environment string `json:"environment"`
}

// Credential is the metadata of a stored credential. Field values are never returned.
type Credential struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Fields      []string `json:"fields"`
}

// CredentialList is the list of credentials (metadata only).
type CredentialList struct {
	Items []Credential `json:"items"`
}

// UpsertCredentialRequest writes a credential. Field values are write-only.
type UpsertCredentialRequest struct {
	Type        string            `json:"type"`
	Description string            `json:"description,omitempty"`
	Fields      map[string]string `json:"fields"`
}

// UpsertCredentialResponse is the result of UpsertCredential.
type UpsertCredentialResponse struct {
	Message    string `json:"message"`
	Credential string `json:"credential"`
}

// API key scopes. write implies read, and admin implies write.
const (
	ScopeRead  = "read"
	ScopeWrite = "write"
	ScopeAdmin = "admin"
	// ScopeWorker only takes the steps of the packages of the key and sends their results.
	ScopeWorker = "worker"
)

// APIKey is an API key without its secret.
type APIKey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Scopes     []string   `json:"scopes"`
	Packages   []string   `json:"packages,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

// APIKeyList is the list of API keys.
type APIKeyList struct {
	Items []APIKey `json:"items"`
}

// CreateAPIKeyRequest creates an API key. Scopes take ScopeRead, ScopeWrite or ScopeAdmin; a
// nil ExpiresAt means the key does not expire.
type CreateAPIKeyRequest struct {
	Name   string   `json:"name"`
	Scopes []string `json:"scopes"`
	// Packages are the ones a key with ScopeWorker works for. Other keys have none.
	Packages  []string   `json:"packages,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// CreateAPIKeyResponse is the new key. Key is the plaintext, returned only once.
type CreateAPIKeyResponse struct {
	APIKey
	Key string `json:"key"`
}

// Health is the body of GET /health.
type Health struct {
	Message string `json:"message"`
}

// Readiness is the body of GET /readyz. Status is "ready" or "not_ready".
type Readiness struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}
