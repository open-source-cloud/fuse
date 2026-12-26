package fuse_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/handlers"
	"github.com/open-source-cloud/fuse/internal/repositories"
	engine "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/open-source-cloud/fuse/pkg/transport"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
)

// The SDK keeps its own copies of the API types so that importing it does not pull the engine
// into other applications. These tests fail when the engine types change and the SDK copies
// were not updated with them.

// jsonFieldNames returns the JSON names of the exported fields of struct type t. Untagged
// embedded structs are flattened, as encoding/json does.
func jsonFieldNames(t reflect.Type) []string {
	names := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			names = append(names, jsonFieldNames(f.Type)...)
			continue
		}
		if name == "" {
			name = f.Name
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func TestContract_TypesMatchEngineJSONFields(t *testing.T) {
	pairs := []struct {
		sdk    any
		engine any
	}{
		// Schemas
		{fuse.Schema{}, engine.GraphSchema{}},
		{fuse.Node{}, engine.NodeSchema{}},
		{fuse.Undo{}, engine.UndoConfig{}},
		{fuse.Edge{}, engine.EdgeSchema{}},
		{fuse.EdgeCondition{}, engine.EdgeCondition{}},
		{fuse.InputMapping{}, engine.InputMapping{}},
		{fuse.RetryPolicy{}, engine.RetryPolicy{}},
		{fuse.Backoff{}, engine.BackoffConfig{}},
		{fuse.NodeTimeout{}, engine.TimeoutConfig{}},
		{fuse.GraphTimeout{}, engine.GraphTimeoutConfig{}},
		{fuse.Merge{}, engine.MergeConfig{}},
		{fuse.Concurrency{}, pkgworkflow.ConcurrencyConfig{}},
		{fuse.Debounce{}, engine.DebounceConfig{}},
		{fuse.SpendLimit{}, pkgworkflow.SpendLimitConfig{}},
		{fuse.TriggerConfig{}, engine.TriggerConfig{}},
		{fuse.OnFailure{}, engine.OnFailureConfig{}},
		{fuse.FailureNotify{}, engine.FailureNotify{}},
		{fuse.OnEnd{}, engine.OnEndConfig{}},
		{fuse.RunEndNotify{}, engine.RunEndNotify{}},
		{fuse.A2AConfig{}, engine.A2AConfig{}},
		{fuse.A2AQuestion{}, engine.A2AQuestion{}},
		{fuse.DataContract{}, engine.DataContract{}},
		{fuse.OutputContract{}, engine.OutputContract{}},
		{fuse.WebhookAuth{}, engine.WebhookAuth{}},
		{fuse.WebhookRequest{}, engine.WebhookRequest{}},
		{fuse.WebhookHeaders{}, engine.WebhookHeaders{}},
		{fuse.WebhookReply{}, engine.WebhookReply{}},
		{fuse.FieldProblem{}, datamodel.Problem{}},
		{fuse.ChatConfig{}, engine.ChatConfig{}},
		{fuse.CronTrigger{}, engine.CronConfig{}},
		{fuse.WebhookTrigger{}, engine.WebhookConfig{}},
		{fuse.WebhookVerify{}, engine.WebhookVerify{}},
		{fuse.WebhookChallenge{}, engine.WebhookChallenge{}},
		{fuse.WebhookResponse{}, engine.WebhookResponse{}},
		{fuse.WebhookTelegram{}, engine.WebhookTelegram{}},
		{fuse.TelegramWebhookResult{}, dtos.TelegramWebhookResult{}},
		{fuse.EventTrigger{}, engine.EventConfig{}},
		{fuse.QueueTrigger{}, engine.QueueConfig{}},
		{fuse.EmailTrigger{}, engine.EmailConfig{}},
		{fuse.SchemaSummary{}, dtos.GraphSchemaSummaryDTO{}},
		{fuse.SchemaStateResponse{}, dtos.SchemaStateResponse{}},
		{fuse.DeleteSchemaResponse{}, dtos.DeleteSchemaResponse{}},
		{fuse.SchemaList{}, dtos.SchemaListResponse{}},
		{fuse.UpsertSchemaResponse{}, dtos.UpsertSchemaResponse{}},
		{fuse.ValidateSchemaResponse{}, dtos.ValidateSchemaResponse{}},
		{fuse.SchemaProblem{}, engine.SchemaProblem{}},
		{fuse.SchemaVersionSummary{}, dtos.SchemaVersionSummary{}},
		{fuse.SchemaVersionList{}, dtos.SchemaVersionListResponse{}},
		{fuse.SchemaVersion{}, dtos.SchemaVersionResponse{}},
		{fuse.ActivateVersionResponse{}, dtos.ActivateVersionResponse{}},
		{fuse.RollbackSchemaRequest{}, dtos.RollbackRequest{}},
		{fuse.RollbackSchemaResponse{}, dtos.RollbackResponse{}},
		{fuse.Pagination{}, dtos.PaginationMetadata{}},
		// Schedules
		{fuse.Schedule{}, dtos.ScheduleDTO{}},
		{fuse.ScheduleList{}, dtos.ScheduleListResponse{}},
		{fuse.ScheduleRun{}, dtos.ScheduleRunDTO{}},
		{fuse.ScheduleRunList{}, dtos.ScheduleRunListResponse{}},
		{fuse.CreateBackfillRequest{}, dtos.CreateBackfillRequest{}},
		{fuse.CreateBackfillResponse{}, dtos.CreateBackfillResponse{}},
		{fuse.Backfill{}, dtos.BackfillDTO{}},
		{fuse.BackfillList{}, dtos.BackfillListResponse{}},
		// Workflows
		{fuse.TriggerWorkflowRequest{}, dtos.TriggerWorkflowRequest{}},
		{fuse.TriggerWorkflowResponse{}, dtos.TriggerWorkflowResponse{}},
		{fuse.WorkflowResult{}, dtos.WorkflowResultResponse{}},
		{fuse.WorkflowStatus{}, dtos.GetWorkflowResponse{}},
		{fuse.FailureNotice{}, dtos.FailureNoticeDTO{}},
		{fuse.EndNotice{}, dtos.EndNoticeDTO{}},
		{fuse.AISpendAmount{}, dtos.AISpendAmount{}},
		{fuse.AISpendReport{}, dtos.AISpendResponse{}},
		{fuse.AISpendItem{}, dtos.AISpendItem{}},
		{fuse.CancelWorkflowResponse{}, dtos.CancelWorkflowResponse{}},
		{fuse.RetryWorkflowRequest{}, dtos.RetryWorkflowRequest{}},
		{fuse.RetryWorkflowResponse{}, dtos.RetryWorkflowResponse{}},
		{fuse.RetryNodeResponse{}, dtos.RetryNodeResponse{}},
		{fuse.ReplayWorkflowRequest{}, dtos.ReplayWorkflowRequest{}},
		{fuse.ReplayWorkflowResponse{}, dtos.ReplayWorkflowResponse{}},
		{fuse.ReplayBatchRequest{}, dtos.CreateReplayBatchRequest{}},
		{fuse.ReplayBatchCreated{}, dtos.CreateReplayBatchResponse{}},
		{fuse.ReplayBatch{}, dtos.ReplayBatchResponse{}},
		{fuse.ReplayBatchCounts{}, dtos.ReplayBatchCounts{}},
		{fuse.ReplayBatchItem{}, dtos.ReplayBatchItem{}},
		{fuse.ReplayBatchState{}, dtos.CancelReplayBatchResponse{}},
		{fuse.FunctionOutput{}, pkgworkflow.FunctionOutput{}},
		{fuse.AsyncResultResponse{}, dtos.AsyncFunctionResultResponse{}},
		{fuse.Awakeable{}, dtos.AwakeableDTO{}},
		{fuse.AwakeableList{}, dtos.AwakeableListResponse{}},
		{fuse.ResolveAwakeableResponse{}, dtos.ResolveAwakeableResponse{}},
		{fuse.ResolveByKeyRequest{}, dtos.ResolveByKeyRequest{}},
		{fuse.ResolveByKeyResponse{}, dtos.ResolveByKeyResponse{}},
		{fuse.ApprovalList{}, dtos.ApprovalListResponse{}},
		{fuse.Approval{}, dtos.ApprovalDTO{}},
		{fuse.ApprovalRecipient{}, dtos.ApprovalRecipientDTO{}},
		{fuse.ExecutionList{}, repositories.ExecutionListResult{}},
		{fuse.ExecutionSummary{}, repositories.ExecutionListItem{}},
		{fuse.ExecutionTrace{}, engine.ExecutionTrace{}},
		{fuse.TraceStep{}, engine.ExecutionStepTrace{}},
		{fuse.StepUndo{}, engine.StepUndoTrace{}},
		{fuse.TraceList{}, dtos.TraceListResponse{}},
		{fuse.ExecutionSnapshot{}, engine.ExecutionSnapshot{}},
		{fuse.SnapshotThread{}, engine.SnapshotThread{}},
		{fuse.SnapshotNodeRun{}, engine.SnapshotNodeRun{}},
		{fuse.SnapshotEvent{}, engine.SnapshotTimelineEvent{}},
		// Packages
		{fuse.Package{}, dtos.PackageDTO{}},
		{fuse.Function{}, dtos.PackagedFunctionDTO{}},
		{fuse.FunctionMetadata{}, dtos.FunctionMetadataDTO{}},
		{fuse.InputMetadata{}, dtos.InputMetadataDTO{}},
		{fuse.OutputMetadata{}, dtos.OutputMetadataDTO{}},
		{fuse.Parameter{}, dtos.ParameterSchemaDTO{}},
		{fuse.PackageList{}, dtos.PackageListResponse{}},
		{fuse.RegisterPackageResponse{}, dtos.RegisterPackageResponse{}},
		{fuse.DeletePackageResponse{}, dtos.DeletePackageResponse{}},
		{fuse.HTTPOperation{}, pkgworkflow.HTTPOperation{}},
		{fuse.HTTPParameter{}, pkgworkflow.HTTPParameter{}},
		{fuse.HTTPRequestBody{}, pkgworkflow.HTTPRequestBody{}},
		{fuse.HTTPBodyField{}, pkgworkflow.HTTPBodyField{}},
		{fuse.HTTPAuth{}, pkgworkflow.HTTPAuth{}},
		{fuse.ImportOpenAPIRequest{}, dtos.ImportOpenAPIRequest{}},
		{fuse.ImportOpenAPIResponse{}, dtos.ImportOpenAPIResponse{}},
		{fuse.SkippedOperation{}, dtos.SkippedOperationDTO{}},
		// Environments, credentials, health
		{fuse.Environment{}, dtos.EnvironmentDTO{}},
		{fuse.EnvironmentList{}, dtos.EnvironmentListResponse{}},
		{fuse.UpsertEnvironmentResponse{}, dtos.UpsertEnvironmentResponse{}},
		{fuse.Credential{}, dtos.CredentialDTO{}},
		{fuse.CredentialList{}, dtos.CredentialListResponse{}},
		{fuse.UpsertCredentialRequest{}, dtos.UpsertCredentialRequest{}},
		{fuse.UpsertCredentialResponse{}, dtos.UpsertCredentialResponse{}},
		// API keys
		{fuse.APIKey{}, dtos.APIKeyDTO{}},
		{fuse.APIKeyList{}, dtos.APIKeyListResponse{}},
		{fuse.CreateAPIKeyRequest{}, dtos.CreateAPIKeyRequest{}},
		{fuse.CreateAPIKeyResponse{}, dtos.CreateAPIKeyResponse{}},
		// Workers
		{fuse.TakeWorkerTasksRequest{}, dtos.TakeWorkerTasksRequest{}},
		{fuse.WorkerTask{}, dtos.WorkerTaskDTO{}},
		{fuse.TakeWorkerTasksResponse{}, dtos.TakeWorkerTasksResponse{}},
		{fuse.WorkerHeartbeatRequest{}, dtos.WorkerHeartbeatRequest{}},
		{fuse.WorkerHeartbeatResponse{}, dtos.WorkerHeartbeatResponse{}},
		{fuse.WorkerResultRequest{}, dtos.WorkerResultRequest{}},
		{fuse.WorkerResultFile{}, dtos.WorkerResultFile{}},
		{fuse.WorkerReleaseRequest{}, dtos.WorkerReleaseRequest{}},
		{fuse.Health{}, dtos.HealthCheckResponse{}},
		{fuse.Readiness{}, dtos.ReadinessResponse{}},
	}
	for _, p := range pairs {
		sdkType, engineType := reflect.TypeOf(p.sdk), reflect.TypeOf(p.engine)
		t.Run(sdkType.Name(), func(t *testing.T) {
			assert.Equal(t, jsonFieldNames(engineType), jsonFieldNames(sdkType),
				"fuse.%s must have the same JSON fields as %s", sdkType.Name(), engineType)
		})
	}
}

func TestContract_ScopesMatchEngine(t *testing.T) {
	assert.Equal(t, string(auth.ScopeRead), fuse.ScopeRead)
	assert.Equal(t, string(auth.ScopeWrite), fuse.ScopeWrite)
	assert.Equal(t, string(auth.ScopeAdmin), fuse.ScopeAdmin)
	assert.Equal(t, string(auth.ScopeWorker), fuse.ScopeWorker)
	assert.Equal(t, string(transport.Pull), fuse.TransportPull)
}

func TestContract_SeveritiesMatchEngine(t *testing.T) {
	assert.Equal(t, string(engine.SeverityError), fuse.SeverityError)
	assert.Equal(t, string(engine.SeverityWarning), fuse.SeverityWarning)
}

func TestContract_ErrorCodesMatchEngine(t *testing.T) {
	assert.Equal(t, handlers.BadRequest, fuse.CodeBadRequest)
	assert.Equal(t, handlers.EntityNotFound, fuse.CodeEntityNotFound)
	assert.Equal(t, handlers.InternalServerError, fuse.CodeInternalError)
	assert.Equal(t, handlers.Unauthorized, fuse.CodeUnauthorized)
	assert.Equal(t, handlers.Forbidden, fuse.CodeForbidden)
	assert.Equal(t, handlers.InvalidInput, fuse.CodeInvalidInput)
	assert.Equal(t, handlers.LeaseLost, fuse.CodeLeaseLost)
}

// TestContract_ExampleSchemasRoundTrip decodes every example workflow with the engine, then
// with the SDK, and checks that the SDK writes back the same JSON the engine does.
func TestContract_ExampleSchemasRoundTrip(t *testing.T) {
	examples := os.DirFS(filepath.Join("..", "..", "examples", "workflows"))
	files, err := fs.Glob(examples, "*.json")
	require.NoError(t, err)
	require.NotEmpty(t, files)

	for _, file := range files {
		t.Run(file, func(t *testing.T) {
			// Arrange
			raw, err := fs.ReadFile(examples, file)
			require.NoError(t, err)
			engineSchema, err := engine.NewGraphSchemaFromJSON(raw)
			require.NoError(t, err)
			engineJSON, err := json.Marshal(engineSchema)
			require.NoError(t, err)

			// Act
			var sdkSchema fuse.Schema
			require.NoError(t, json.Unmarshal(engineJSON, &sdkSchema))
			sdkJSON, err := json.Marshal(sdkSchema)
			require.NoError(t, err)

			// Assert
			assert.JSONEq(t, string(engineJSON), string(sdkJSON))
		})
	}
}
