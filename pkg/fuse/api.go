package fuse

import (
	"context"
	"encoding/json"
	"time"
)

// API is every engine operation the SDK offers. *Client implements it over HTTP. Code that
// calls the engine can depend on API to swap in a fake in tests, or another transport later.
type API interface {
	// Workflows
	TriggerWorkflow(ctx context.Context, req TriggerWorkflowRequest) (*TriggerWorkflowResponse, error)
	TriggerWebhook(ctx context.Context, path string, payload any) (*TriggerWorkflowResponse, error)
	GetWorkflow(ctx context.Context, workflowID string) (*WorkflowStatus, error)
	GetWorkflowResult(ctx context.Context, workflowID string, wait time.Duration) (*WorkflowResult, error)
	WaitForWorkflow(ctx context.Context, workflowID string, interval time.Duration) (*WorkflowStatus, error)
	CancelWorkflow(ctx context.Context, workflowID, reason string) (*CancelWorkflowResponse, error)
	CancelWorkflowWithoutUndo(ctx context.Context, workflowID, reason string) (*CancelWorkflowResponse, error)
	RetryWorkflow(ctx context.Context, workflowID string, req RetryWorkflowRequest) (*RetryWorkflowResponse, error)
	RetryNode(ctx context.Context, workflowID, execID string) (*RetryNodeResponse, error)
	ReplayWorkflow(ctx context.Context, workflowID string, req ReplayWorkflowRequest) (*ReplayWorkflowResponse, error)
	CreateReplayBatch(ctx context.Context, req ReplayBatchRequest) (*ReplayBatchCreated, error)
	GetReplayBatch(ctx context.Context, batchID string, after int) (*ReplayBatch, error)
	CancelReplayBatch(ctx context.Context, batchID string) (*ReplayBatchState, error)
	SendAsyncResult(ctx context.Context, workflowID, execID string, result FunctionOutput) (*AsyncResultResponse, error)
	ListAwakeables(ctx context.Context, workflowID string) (*AwakeableList, error)
	ResolveAwakeable(ctx context.Context, awakeableID string, data map[string]any) (*ResolveAwakeableResponse, error)
	ResolveByKey(ctx context.Context, req ResolveByKeyRequest) (*ResolveByKeyResponse, error)
	ListApprovals(ctx context.Context, workflowID string) (*ApprovalList, error)
	GetWorkflowTrace(ctx context.Context, workflowID string) (*ExecutionTrace, error)
	GetWorkflowSnapshot(ctx context.Context, workflowID string) (*ExecutionSnapshot, error)
	GetWorkflowSnapshotWithoutData(ctx context.Context, workflowID string) (*ExecutionSnapshot, error)
	ListWorkflows(ctx context.Context, opts ListWorkflowsOptions) (*ExecutionList, error)
	AISpend(ctx context.Context, opts AISpendOptions) (*AISpendReport, error)
	ListExecutions(ctx context.Context, schemaID string, opts ListExecutionsOptions) (*ExecutionList, error)
	ListSchemaTraces(ctx context.Context, schemaID string, opts ListTracesOptions) (*TraceList, error)

	// Schemas
	UpsertSchema(ctx context.Context, schemaID string, schema Schema) (*UpsertSchemaResponse, error)
	UpsertSchemaJSON(ctx context.Context, schemaID string, schema json.RawMessage) (*UpsertSchemaResponse, error)
	UpsertSchemaJSONWithComment(ctx context.Context, schemaID string, schema json.RawMessage, comment string) (*UpsertSchemaResponse, error)
	GetSchema(ctx context.Context, schemaID string) (*Schema, error)
	GetSchemaJSON(ctx context.Context, schemaID string) (json.RawMessage, error)
	ListSchemas(ctx context.Context) (*SchemaList, error)
	ListSchemaVersions(ctx context.Context, schemaID string) (*SchemaVersionList, error)
	GetSchemaVersion(ctx context.Context, schemaID string, version int) (*SchemaVersion, error)
	ActivateSchemaVersion(ctx context.Context, schemaID string, version int) (*ActivateVersionResponse, error)
	RollbackSchema(ctx context.Context, schemaID string, req RollbackSchemaRequest) (*RollbackSchemaResponse, error)

	// Schedules
	ListSchedules(ctx context.Context) (*ScheduleList, error)
	GetSchedule(ctx context.Context, schemaID string) (*Schedule, error)
	PauseSchedule(ctx context.Context, schemaID, reason string) (*Schedule, error)
	ResumeSchedule(ctx context.Context, schemaID string, runMissed bool) (*Schedule, error)
	ListScheduleRuns(ctx context.Context, schemaID string, opts ListScheduleRunsOptions) (*ScheduleRunList, error)
	CreateBackfill(ctx context.Context, schemaID string, req CreateBackfillRequest) (*CreateBackfillResponse, error)
	ListBackfills(ctx context.Context, schemaID string) (*BackfillList, error)
	CancelBackfill(ctx context.Context, schemaID, backfillID string) (*Backfill, error)

	// Packages
	RegisterPackage(ctx context.Context, packageID string, pkg Package) (*RegisterPackageResponse, error)
	GetPackage(ctx context.Context, packageID string) (*Package, error)
	ListPackages(ctx context.Context) (*PackageList, error)
	DeletePackage(ctx context.Context, packageID string) (*DeletePackageResponse, error)

	// Workers
	TakeWorkerTasks(ctx context.Context, req TakeWorkerTasksRequest) (*TakeWorkerTasksResponse, error)
	HeartbeatWorkerTask(ctx context.Context, taskID string, req WorkerHeartbeatRequest) (*WorkerHeartbeatResponse, error)
	SendWorkerResult(ctx context.Context, taskID string, req WorkerResultRequest) error
	ReleaseWorkerTask(ctx context.Context, taskID string, req WorkerReleaseRequest) error

	// Environments and credentials
	ListEnvironments(ctx context.Context) (*EnvironmentList, error)
	GetEnvironment(ctx context.Context, name string) (*Environment, error)
	UpsertEnvironment(ctx context.Context, name string, env Environment) (*UpsertEnvironmentResponse, error)
	DeleteEnvironment(ctx context.Context, name string) error
	ListCredentials(ctx context.Context) (*CredentialList, error)
	GetCredential(ctx context.Context, id string) (*Credential, error)
	UpsertCredential(ctx context.Context, id, environment string, req UpsertCredentialRequest) (*UpsertCredentialResponse, error)
	DeleteCredential(ctx context.Context, id, environment string) error

	// API keys
	ListAPIKeys(ctx context.Context) (*APIKeyList, error)
	CreateAPIKey(ctx context.Context, req CreateAPIKeyRequest) (*CreateAPIKeyResponse, error)
	GetAPIKey(ctx context.Context, id string) (*APIKey, error)
	RevokeAPIKey(ctx context.Context, id string) error

	// Health
	Health(ctx context.Context) (*Health, error)
	Ready(ctx context.Context) (*Readiness, error)
}

var _ API = (*Client)(nil)
