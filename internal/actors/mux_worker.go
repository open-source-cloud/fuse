package actors

import (
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/handlers"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

type (
	// Factories is a map of factories
	Factories map[string]gen.ProcessFactory
	// Workers is a map of workers
	Workers struct {
		workers   []WebWorker
		factories Factories
	}
	// WorkerPoolConfig is the configuration for a worker pool
	WorkerPoolConfig struct {
		Name     gen.Atom
		PoolSize int64
	}
	// WebWorker is a worker
	WebWorker struct {
		Name    gen.Atom
		Pattern string
		Methods []string
		Timeout time.Duration
		// MaxBody, when set, makes the server read the body before a worker gets the request, up to
		// this many bytes.
		MaxBody    int64
		PoolConfig WorkerPoolConfig
	}
)

// startWorkers is the number of requests that start a workflow served at once. Each one waits for the
// database and the object store to save it.
const startWorkers = 16

// NewWorkers creates a new Workers
func NewWorkers() *Workers {
	return &Workers{
		workers: append(testSetWorkers(), []WebWorker{
			{
				Name:    handlers.HealthCheckHandlerName,
				Pattern: "/health",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.HealthCheckHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.LivenessHandlerName,
				Pattern: "/healthz",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.LivenessHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ReadinessHandlerName,
				Pattern: "/readyz",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ReadinessHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.TriggerWorkflowHandlerName,
				Pattern: "/v1/workflows/trigger",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				MaxBody: handlers.MaxTriggerBody,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.TriggerWorkflowHandlerPoolName,
					PoolSize: startWorkers,
				},
			},
			{
				Name:    handlers.AsyncFunctionResultHandlerName,
				Pattern: "/v1/workflows/{workflowID}/execs/{execID}",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.AsyncFunctionResultHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ListSchemasHandlerName,
				Pattern: "/v1/schemas",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ListSchemasHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.WorkflowSchemaHandlerName,
				Pattern: "/v1/schemas/{schemaID}",
				Methods: []string{"PUT", "GET", "DELETE"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.WorkflowSchemaHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ValidateSchemaHandlerName,
				Pattern: "/v1/schemas/{schemaID}/validate",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ValidateSchemaHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.PackagesHandlerName,
				Pattern: "/v1/packages",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.PackagesHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				// Registered before /v1/packages/{packageID:.+}, which serves GET, PUT and DELETE.
				Name:    handlers.ImportOpenAPIPackageHandlerName,
				Pattern: "/v1/packages/openapi",
				Methods: []string{"POST"},
				Timeout: 30 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ImportOpenAPIPackageHandlerPoolName,
					PoolSize: 2,
				},
			},
			{
				Name: handlers.RegisterPackageHandlerName,
				// packageID may contain slashes (e.g. fuse/pkg/logic); default {var} is single-segment only.
				Pattern: "/v1/packages/{packageID:.+}",
				Methods: []string{"GET", "PUT", "DELETE"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.RegisterPackageHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.EnvironmentsHandlerName,
				Pattern: "/v1/environments",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.EnvironmentsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.EnvironmentHandlerName,
				Pattern: "/v1/environments/{name}",
				Methods: []string{"GET", "PUT", "DELETE"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.EnvironmentHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.DataModelsHandlerName,
				Pattern: "/v1/data-models",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.DataModelsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.DataModelHandlerName,
				Pattern: "/v1/data-models/{modelID}",
				Methods: []string{"GET", "PUT", "DELETE"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.DataModelHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.DataModelVersionsHandlerName,
				Pattern: "/v1/data-models/{modelID}/versions",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.DataModelVersionsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.DataModelFromSQLHandlerName,
				Pattern: "/v1/data-models/{modelID}/from-sql",
				Methods: []string{"POST"},
				Timeout: 40 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.DataModelFromSQLHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.DataTablesHandlerName,
				Pattern: "/v1/data-tables",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.DataTablesHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.DataTableHandlerName,
				Pattern: "/v1/data-tables/{table}",
				Methods: []string{"GET", "PUT", "DELETE"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.DataTableHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.DataTableQueryHandlerName,
				Pattern: "/v1/data-tables/{table}/query",
				Methods: []string{"POST", handlers.MethodQuery},
				Timeout: 40 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.DataTableQueryHandlerPoolName,
					PoolSize: 10,
				},
			},
			{
				Name:    handlers.GraphQLHandlerName,
				Pattern: "/v1/graphql",
				Methods: []string{"POST", handlers.MethodQuery},
				Timeout: 40 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.GraphQLHandlerPoolName,
					PoolSize: 10,
				},
			},
			{
				Name:    handlers.CredentialsHandlerName,
				Pattern: "/v1/credentials",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.CredentialsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.CredentialHandlerName,
				Pattern: "/v1/credentials/{id}",
				Methods: []string{"GET", "PUT", "DELETE"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.CredentialHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.APIKeysHandlerName,
				Pattern: "/v1/api-keys",
				Methods: []string{"GET", "POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.APIKeysHandlerPoolName,
					PoolSize: 2,
				},
			},
			{
				Name:    handlers.APIKeyHandlerName,
				Pattern: "/v1/api-keys/{id}",
				Methods: []string{"GET", "DELETE"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.APIKeyHandlerPoolName,
					PoolSize: 2,
				},
			},
			{
				Name:    handlers.ListSchemaVersionsHandlerName,
				Pattern: "/v1/schemas/{schemaID}/versions",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ListSchemaVersionsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.GetSchemaVersionHandlerName,
				Pattern: "/v1/schemas/{schemaID}/versions/{version}",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.GetSchemaVersionHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ActivateSchemaVersionHandlerName,
				Pattern: "/v1/schemas/{schemaID}/versions/{version}/activate",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ActivateSchemaVersionHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.RollbackSchemaHandlerName,
				Pattern: "/v1/schemas/{schemaID}/rollback",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.RollbackSchemaHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ListExecutionsHandlerName,
				Pattern: "/v1/schemas/{schemaID}/executions",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ListExecutionsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.DisableSchemaHandlerName,
				Pattern: "/v1/schemas/{schemaID}/disable",
				Methods: []string{"POST"},
				Timeout: 20 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.DisableSchemaHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.EnableSchemaHandlerName,
				Pattern: "/v1/schemas/{schemaID}/enable",
				Methods: []string{"POST"},
				Timeout: 20 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.EnableSchemaHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.SchedulesHandlerName,
				Pattern: "/v1/schedules",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.SchedulesHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ScheduleHandlerName,
				Pattern: "/v1/schemas/{schemaID}/schedule",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ScheduleHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.PauseScheduleHandlerName,
				Pattern: "/v1/schemas/{schemaID}/schedule/pause",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.PauseScheduleHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ResumeScheduleHandlerName,
				Pattern: "/v1/schemas/{schemaID}/schedule/resume",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ResumeScheduleHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ScheduleRunsHandlerName,
				Pattern: "/v1/schemas/{schemaID}/schedule/runs",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ScheduleRunsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ScheduleBackfillsHandlerName,
				Pattern: "/v1/schemas/{schemaID}/schedule/backfills",
				Methods: []string{"GET", "POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ScheduleBackfillsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.CancelBackfillHandlerName,
				Pattern: "/v1/schemas/{schemaID}/schedule/backfills/{backfillID}/cancel",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.CancelBackfillHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ListWorkflowsHandlerName,
				Pattern: "/v1/workflows",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ListWorkflowsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.WorkerTakeHandlerName,
				Pattern: "/v1/worker/take",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.WorkerTakeHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.WorkerTaskHandlerName,
				Pattern: "/v1/worker/tasks/{taskID}/{action:heartbeat|result|release}",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				MaxBody: handlers.MaxWorkerResult,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.WorkerTaskHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.AISpendHandlerName,
				Pattern: "/v1/ai/spend",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.AISpendHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.GetWorkflowHandlerName,
				Pattern: "/v1/workflows/{workflowID}",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.GetWorkflowHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.GetWorkflowResultHandlerName,
				Pattern: "/v1/workflows/{workflowID}/result",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.GetWorkflowResultHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.CancelWorkflowHandlerName,
				Pattern: "/v1/workflows/{workflowID}/cancel",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.CancelWorkflowHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.GetWorkflowSnapshotHandlerName,
				Pattern: "/v1/workflows/{workflowID}/snapshot",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.GetWorkflowSnapshotHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.RetryNodeHandlerName,
				Pattern: "/v1/workflows/{workflowID}/retry-node",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.RetryNodeHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.RetryWorkflowHandlerName,
				Pattern: "/v1/workflows/{workflowID}/retry",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.RetryWorkflowHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ReplayWorkflowHandlerName,
				Pattern: "/v1/workflows/{workflowID}/replay",
				Methods: []string{"POST"},
				Timeout: 30 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ReplayWorkflowHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ReplayBatchesHandlerName,
				Pattern: "/v1/replays",
				Methods: []string{"POST"},
				Timeout: 30 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ReplayBatchesHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ReplayBatchHandlerName,
				Pattern: "/v1/replays/{batchID}",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ReplayBatchHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.CancelReplayBatchHandlerName,
				Pattern: "/v1/replays/{batchID}/cancel",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.CancelReplayBatchHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.AgentMemoryHandlerName,
				Pattern: "/v1/schemas/{schemaID}/memories/{memoryID}",
				Methods: []string{"GET", "DELETE"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.AgentMemoryHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ListAwakeablesHandlerName,
				Pattern: "/v1/workflows/{workflowID}/awakeables",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ListAwakeablesHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ResolveAwakeableHandlerName,
				Pattern: "/v1/awakeables/{awakeableID}/resolve",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ResolveAwakeableHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.ResolveByKeyHandlerName,
				Pattern: "/v1/awakeables/resolve",
				Methods: []string{"POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ResolveByKeyHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.WorkflowTraceHandlerName,
				Pattern: "/v1/workflows/{workflowID}/trace",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.WorkflowTraceHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.SchemaTracesHandlerName,
				Pattern: "/v1/schemas/{schemaID}/traces",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.SchemaTracesHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				Name:    handlers.WebhookHandlerName,
				Pattern: "/v1/hooks/{path:.+}",
				Methods: []string{"POST", "GET", "PUT", "PATCH", "DELETE"},
				Timeout: 30 * time.Second,
				MaxBody: workflow.MaxWebhookBody,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.WebhookHandlerPoolName,
					PoolSize: startWorkers,
				},
			},
			{
				Name:    handlers.WorkflowApprovalsHandlerName,
				Pattern: "/v1/workflows/{workflowID}/approvals",
				Methods: []string{"GET"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.WorkflowApprovalsHandlerPoolName,
					PoolSize: 3,
				},
			},
			{
				// Outside /v1: the person answering has no API key, the token in the link is the
				// credential (ADR-0046).
				Name:    handlers.ApprovalPageHandlerName,
				Pattern: approval.PathPrefix + "{token}",
				Methods: []string{"GET", "HEAD", "POST"},
				Timeout: 10 * time.Second,
				PoolConfig: WorkerPoolConfig{
					Name:     handlers.ApprovalPageHandlerPoolName,
					PoolSize: 3,
				},
			},
		}...),
		factories: make(map[string]gen.ProcessFactory),
	}
}

// testSetWorkers are the routes of ADR-0083.
func testSetWorkers() []WebWorker {
	worker := func(name gen.Atom, pattern string, methods ...string) WebWorker {
		return WebWorker{
			Name: name, Pattern: pattern, Methods: methods,
			// Examples can add up to many megabytes, read from or written to the object store.
			Timeout:    30 * time.Second,
			PoolConfig: WorkerPoolConfig{Name: name + handlers.TestSetHandlerPoolSuffix, PoolSize: 3},
		}
	}
	return []WebWorker{
		worker(handlers.TestSetsHandlerName, "/v1/test-sets", "GET"),
		worker(handlers.TestSetHandlerName, "/v1/test-sets/{testSetID}", "GET", "PUT", "DELETE"),
		worker(handlers.TestExamplesHandlerName, "/v1/test-sets/{testSetID}/examples", "GET", "PUT"),
		worker(handlers.TestExampleHandlerName, "/v1/test-sets/{testSetID}/examples/{exampleID}", "DELETE"),
		worker(handlers.TestRunsHandlerName, "/v1/test-sets/{testSetID}/runs", "GET", "POST"),
		worker(handlers.TestRunHandlerName, "/v1/test-runs/{runID}", "GET"),
		worker(handlers.TestRunResultsHandlerName, "/v1/test-runs/{runID}/results", "GET"),
		worker(handlers.TestRunCancelHandlerName, "/v1/test-runs/{runID}/cancel", "POST"),
		worker(handlers.TestRunCompareHandlerName, "/v1/test-runs/{runID}/compare/{otherID}", "GET"),
	}
}

// AddFactory adds a factory to the factories map
func (w *Workers) AddFactory(name string, factory gen.ProcessFactory) {
	w.factories[name] = factory
}

// GetFactory gets a factory from the factories map
func (w *Workers) GetFactory(name string) (gen.ProcessFactory, bool) {
	factory, ok := w.factories[name]
	return factory, ok
}

// GetAll gets all workers
func (w *Workers) GetAll() []WebWorker {
	return w.workers
}
