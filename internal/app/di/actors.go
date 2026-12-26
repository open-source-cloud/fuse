package di

import (
	"database/sql"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/a2aserver"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors"
	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/chatserver"
	"github.com/open-source-cloud/fuse/internal/handlers"
	"github.com/open-source-cloud/fuse/internal/readiness"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/services"
	"go.uber.org/fx"
)

type workerHandlerRegistrationParams struct {
	fx.In

	HealthCheckHandlerFactory           *handlers.HealthCheckHandlerFactory
	LivenessHandlerFactory              *handlers.LivenessHandlerFactory
	ReadinessHandlerFactory             *handlers.ReadinessHandlerFactory
	AsyncFunctionResultHandlerFactory   *handlers.AsyncFunctionResultHandlerFactory
	WorkflowSchemaHandlerFactory        *handlers.WorkflowSchemaHandlerFactory
	ListSchemasHandlerFactory           *handlers.ListSchemasHandlerFactory
	ValidateSchemaHandlerFactory        *handlers.ValidateSchemaHandlerFactory
	TriggerWorkflowHandlerFactory       *handlers.TriggerWorkflowHandlerFactory
	PackagesHandlerFactory              *handlers.PackagesHandlerFactory
	RegisterPackageHandlerFactory       *handlers.RegisterPackageHandlerFactory
	ImportOpenAPIPackageHandlerFactory  *handlers.ImportOpenAPIPackageHandlerFactory
	GetWorkflowHandlerFactory           *handlers.GetWorkflowHandlerFactory
	AISpendHandlerFactory               *handlers.AISpendHandlerFactory
	GetWorkflowResultHandlerFactory     *handlers.GetWorkflowResultHandlerFactory
	CancelWorkflowHandlerFactory        *handlers.CancelWorkflowHandlerFactory
	ListAwakeablesHandlerFactory        *handlers.ListAwakeablesHandlerFactory
	ResolveAwakeableHandlerFactory      *handlers.ResolveAwakeableHandlerFactory
	ResolveByKeyHandlerFactory          *handlers.ResolveByKeyHandlerFactory
	GetWorkflowSnapshotHandlerFactory   *handlers.GetWorkflowSnapshotHandlerFactory
	RetryNodeHandlerFactory             *handlers.RetryNodeHandlerFactory
	RetryWorkflowHandlerFactory         *handlers.RetryWorkflowHandlerFactory
	ReplayWorkflowHandlerFactory        *handlers.ReplayWorkflowHandlerFactory
	ReplayBatchesHandlerFactory         *handlers.ReplayBatchesHandlerFactory
	ReplayBatchHandlerFactory           *handlers.ReplayBatchHandlerFactory
	CancelReplayBatchHandlerFactory     *handlers.CancelReplayBatchHandlerFactory
	ListExecutionsHandlerFactory        *handlers.ListExecutionsHandlerFactory
	ListWorkflowsHandlerFactory         *handlers.ListWorkflowsHandlerFactory
	WorkflowTraceHandlerFactory         *handlers.WorkflowTraceHandlerFactory
	SchemaTracesHandlerFactory          *handlers.SchemaTracesHandlerFactory
	WebhookHandlerFactory               *handlers.WebhookHandlerFactory
	ListSchemaVersionsHandlerFactory    *handlers.ListSchemaVersionsHandlerFactory
	GetSchemaVersionHandlerFactory      *handlers.GetSchemaVersionHandlerFactory
	ActivateSchemaVersionHandlerFactory *handlers.ActivateSchemaVersionHandlerFactory
	RollbackSchemaHandlerFactory        *handlers.RollbackSchemaHandlerFactory
	EnvironmentsHandlerFactory          *handlers.EnvironmentsHandlerFactory
	EnvironmentHandlerFactory           *handlers.EnvironmentHandlerFactory
	DataModelsHandlerFactory            *handlers.DataModelsHandlerFactory
	DataModelHandlerFactory             *handlers.DataModelHandlerFactory
	DataModelVersionsHandlerFactory     *handlers.DataModelVersionsHandlerFactory
	DataModelFromSQLHandlerFactory      *handlers.DataModelFromSQLHandlerFactory
	DataTablesHandlerFactory            *handlers.DataTablesHandlerFactory
	DataTableHandlerFactory             *handlers.DataTableHandlerFactory
	DataTableQueryHandlerFactory        *handlers.DataTableQueryHandlerFactory
	GraphQLHandlerFactory               *handlers.GraphQLHandlerFactory
	CredentialsHandlerFactory           *handlers.CredentialsHandlerFactory
	CredentialHandlerFactory            *handlers.CredentialHandlerFactory
	AgentMemoryHandlerFactory           *handlers.AgentMemoryHandlerFactory
	APIKeysHandlerFactory               *handlers.APIKeysHandlerFactory
	APIKeyHandlerFactory                *handlers.APIKeyHandlerFactory
	TestSetHandlers                     handlers.TestSetHandlers
	ApprovalPageHandlerFactory          *handlers.ApprovalPageHandlerFactory
	WorkflowApprovalsHandlerFactory     *handlers.WorkflowApprovalsHandlerFactory
	DisableSchemaHandlerFactory         *handlers.DisableSchemaHandlerFactory
	EnableSchemaHandlerFactory          *handlers.EnableSchemaHandlerFactory
	SchedulesHandlerFactory             *handlers.SchedulesHandlerFactory
	ScheduleHandlerFactory              *handlers.ScheduleHandlerFactory
	PauseScheduleHandlerFactory         *handlers.PauseScheduleHandlerFactory
	ResumeScheduleHandlerFactory        *handlers.ResumeScheduleHandlerFactory
	ScheduleRunsHandlerFactory          *handlers.ScheduleRunsHandlerFactory
	ScheduleBackfillsHandlerFactory     *handlers.ScheduleBackfillsHandlerFactory
	CancelBackfillHandlerFactory        *handlers.CancelBackfillHandlerFactory
	WorkerTakeHandlerFactory            *handlers.WorkerTakeHandlerFactory
	WorkerTaskHandlerFactory            *handlers.WorkerTaskHandlerFactory
}

// newWorkers builds the HTTP worker registry with all handler factories registered.
// It must be an fx.Provide (not Invoke) so *Workers is populated before gen.Node starts
// and MuxServerSup spawns pool children.
func newWorkers(p workerHandlerRegistrationParams) *actors.Workers {
	w := actors.NewWorkers()
	w.AddFactory(handlers.HealthCheckHandlerName, p.HealthCheckHandlerFactory.Factory)
	w.AddFactory(handlers.LivenessHandlerName, p.LivenessHandlerFactory.Factory)
	w.AddFactory(handlers.ReadinessHandlerName, p.ReadinessHandlerFactory.Factory)
	w.AddFactory(handlers.AsyncFunctionResultHandlerName, p.AsyncFunctionResultHandlerFactory.Factory)
	w.AddFactory(handlers.WorkflowSchemaHandlerName, p.WorkflowSchemaHandlerFactory.Factory)
	w.AddFactory(handlers.ListSchemasHandlerName, p.ListSchemasHandlerFactory.Factory)
	w.AddFactory(handlers.ValidateSchemaHandlerName, p.ValidateSchemaHandlerFactory.Factory)
	w.AddFactory(handlers.TriggerWorkflowHandlerName, p.TriggerWorkflowHandlerFactory.Factory)
	w.AddFactory(handlers.PackagesHandlerName, p.PackagesHandlerFactory.Factory)
	w.AddFactory(handlers.RegisterPackageHandlerName, p.RegisterPackageHandlerFactory.Factory)
	w.AddFactory(handlers.ImportOpenAPIPackageHandlerName, p.ImportOpenAPIPackageHandlerFactory.Factory)
	w.AddFactory(handlers.GetWorkflowHandlerName, p.GetWorkflowHandlerFactory.Factory)
	w.AddFactory(handlers.AISpendHandlerName, p.AISpendHandlerFactory.Factory)
	w.AddFactory(handlers.GetWorkflowResultHandlerName, p.GetWorkflowResultHandlerFactory.Factory)
	w.AddFactory(handlers.CancelWorkflowHandlerName, p.CancelWorkflowHandlerFactory.Factory)
	w.AddFactory(handlers.ListAwakeablesHandlerName, p.ListAwakeablesHandlerFactory.Factory)
	w.AddFactory(handlers.ResolveAwakeableHandlerName, p.ResolveAwakeableHandlerFactory.Factory)
	w.AddFactory(handlers.ResolveByKeyHandlerName, p.ResolveByKeyHandlerFactory.Factory)
	w.AddFactory(handlers.GetWorkflowSnapshotHandlerName, p.GetWorkflowSnapshotHandlerFactory.Factory)
	w.AddFactory(handlers.RetryNodeHandlerName, p.RetryNodeHandlerFactory.Factory)
	w.AddFactory(handlers.RetryWorkflowHandlerName, p.RetryWorkflowHandlerFactory.Factory)
	w.AddFactory(handlers.ReplayWorkflowHandlerName, p.ReplayWorkflowHandlerFactory.Factory)
	w.AddFactory(handlers.ReplayBatchesHandlerName, p.ReplayBatchesHandlerFactory.Factory)
	w.AddFactory(handlers.ReplayBatchHandlerName, p.ReplayBatchHandlerFactory.Factory)
	w.AddFactory(handlers.CancelReplayBatchHandlerName, p.CancelReplayBatchHandlerFactory.Factory)
	w.AddFactory(handlers.ListExecutionsHandlerName, p.ListExecutionsHandlerFactory.Factory)
	w.AddFactory(handlers.ListWorkflowsHandlerName, p.ListWorkflowsHandlerFactory.Factory)
	w.AddFactory(handlers.WorkflowTraceHandlerName, p.WorkflowTraceHandlerFactory.Factory)
	w.AddFactory(handlers.SchemaTracesHandlerName, p.SchemaTracesHandlerFactory.Factory)
	w.AddFactory(handlers.WebhookHandlerName, p.WebhookHandlerFactory.Factory)
	w.AddFactory(handlers.ListSchemaVersionsHandlerName, p.ListSchemaVersionsHandlerFactory.Factory)
	w.AddFactory(handlers.GetSchemaVersionHandlerName, p.GetSchemaVersionHandlerFactory.Factory)
	w.AddFactory(handlers.ActivateSchemaVersionHandlerName, p.ActivateSchemaVersionHandlerFactory.Factory)
	w.AddFactory(handlers.RollbackSchemaHandlerName, p.RollbackSchemaHandlerFactory.Factory)
	w.AddFactory(handlers.EnvironmentsHandlerName, p.EnvironmentsHandlerFactory.Factory)
	w.AddFactory(handlers.EnvironmentHandlerName, p.EnvironmentHandlerFactory.Factory)
	w.AddFactory(handlers.DataModelsHandlerName, p.DataModelsHandlerFactory.Factory)
	w.AddFactory(handlers.DataModelHandlerName, p.DataModelHandlerFactory.Factory)
	w.AddFactory(handlers.DataModelVersionsHandlerName, p.DataModelVersionsHandlerFactory.Factory)
	w.AddFactory(handlers.DataModelFromSQLHandlerName, p.DataModelFromSQLHandlerFactory.Factory)
	w.AddFactory(handlers.DataTablesHandlerName, p.DataTablesHandlerFactory.Factory)
	w.AddFactory(handlers.DataTableHandlerName, p.DataTableHandlerFactory.Factory)
	w.AddFactory(handlers.DataTableQueryHandlerName, p.DataTableQueryHandlerFactory.Factory)
	w.AddFactory(handlers.GraphQLHandlerName, p.GraphQLHandlerFactory.Factory)
	w.AddFactory(handlers.CredentialsHandlerName, p.CredentialsHandlerFactory.Factory)
	w.AddFactory(handlers.CredentialHandlerName, p.CredentialHandlerFactory.Factory)
	w.AddFactory(handlers.AgentMemoryHandlerName, p.AgentMemoryHandlerFactory.Factory)
	w.AddFactory(handlers.APIKeysHandlerName, p.APIKeysHandlerFactory.Factory)
	w.AddFactory(handlers.APIKeyHandlerName, p.APIKeyHandlerFactory.Factory)
	w.AddFactory(handlers.ApprovalPageHandlerName, p.ApprovalPageHandlerFactory.Factory)
	w.AddFactory(handlers.WorkflowApprovalsHandlerName, p.WorkflowApprovalsHandlerFactory.Factory)
	w.AddFactory(handlers.DisableSchemaHandlerName, p.DisableSchemaHandlerFactory.Factory)
	w.AddFactory(handlers.EnableSchemaHandlerName, p.EnableSchemaHandlerFactory.Factory)
	w.AddFactory(handlers.SchedulesHandlerName, p.SchedulesHandlerFactory.Factory)
	w.AddFactory(handlers.ScheduleHandlerName, p.ScheduleHandlerFactory.Factory)
	w.AddFactory(handlers.PauseScheduleHandlerName, p.PauseScheduleHandlerFactory.Factory)
	w.AddFactory(handlers.ResumeScheduleHandlerName, p.ResumeScheduleHandlerFactory.Factory)
	w.AddFactory(handlers.ScheduleRunsHandlerName, p.ScheduleRunsHandlerFactory.Factory)
	w.AddFactory(handlers.ScheduleBackfillsHandlerName, p.ScheduleBackfillsHandlerFactory.Factory)
	w.AddFactory(handlers.CancelBackfillHandlerName, p.CancelBackfillHandlerFactory.Factory)
	w.AddFactory(handlers.WorkerTakeHandlerName, p.WorkerTakeHandlerFactory.Factory)
	w.AddFactory(handlers.WorkerTaskHandlerName, p.WorkerTaskHandlerFactory.Factory)
	for name, factory := range p.TestSetHandlers {
		w.AddFactory(name, factory)
	}
	return w
}

// WorkerModule FX module with the worker providers
var WorkerModule = fx.Module(
	"worker",
	fx.Provide(
		handlers.NewAsyncFunctionResultHandlerFactory,
		handlers.NewWorkflowSchemaHandlerFactory,
		handlers.NewListSchemasHandlerFactory,
		handlers.NewValidateSchemaHandlerFactory,
		handlers.NewTriggerWorkflowHandlerFactory,
		handlers.NewHealthCheckHandler,
		handlers.NewLivenessHandler,
		provideReadinessHandlerFactory,
		handlers.NewPackagesHandler,
		handlers.NewRegisterPackageHandler,
		handlers.NewImportOpenAPIPackageHandler,
		handlers.NewGetWorkflowHandlerFactory,
		handlers.NewAISpendHandlerFactory,
		handlers.NewGetWorkflowResultHandlerFactory,
		handlers.NewCancelWorkflowHandlerFactory,
		handlers.NewListAwakeablesHandlerFactory,
		handlers.NewResolveAwakeableHandlerFactory,
		handlers.NewResolveByKeyHandlerFactory,
		handlers.NewGetWorkflowSnapshotHandlerFactory,
		handlers.NewRetryNodeHandlerFactory,
		handlers.NewRetryWorkflowHandlerFactory,
		handlers.NewReplayWorkflowHandlerFactory,
		handlers.NewReplayBatchesHandlerFactory,
		handlers.NewReplayBatchHandlerFactory,
		handlers.NewCancelReplayBatchHandlerFactory,
		handlers.NewListExecutionsHandlerFactory,
		handlers.NewListWorkflowsHandlerFactory,
		handlers.NewWorkflowTraceHandlerFactory,
		handlers.NewSchemaTracesHandlerFactory,
		handlers.NewWebhookHandlerFactory,
		handlers.NewListSchemaVersionsHandlerFactory,
		handlers.NewGetSchemaVersionHandlerFactory,
		handlers.NewActivateSchemaVersionHandlerFactory,
		handlers.NewRollbackSchemaHandlerFactory,
		handlers.NewEnvironmentsHandler,
		handlers.NewEnvironmentHandler,
		handlers.NewDataModelsHandler,
		handlers.NewDataModelHandler,
		handlers.NewDataModelVersionsHandler,
		handlers.NewDataModelFromSQLHandler,
		handlers.NewDataTablesHandler,
		handlers.NewDataTableHandler,
		handlers.NewDataTableQueryHandler,
		handlers.NewGraphQLHandler,
		handlers.NewCredentialsHandler,
		handlers.NewCredentialHandler,
		handlers.NewAgentMemoryHandlerFactory,
		handlers.NewAPIKeysHandler,
		handlers.NewAPIKeyHandler,
		handlers.NewTestSetHandlers,
		handlers.NewApprovalPageHandlerFactory,
		handlers.NewWorkflowApprovalsHandlerFactory,
		handlers.NewDisableSchemaHandlerFactory,
		handlers.NewEnableSchemaHandlerFactory,
		handlers.NewSchedulesHandlerFactory,
		handlers.NewScheduleHandlerFactory,
		handlers.NewPauseScheduleHandlerFactory,
		handlers.NewResumeScheduleHandlerFactory,
		handlers.NewScheduleRunsHandlerFactory,
		handlers.NewScheduleBackfillsHandlerFactory,
		handlers.NewCancelBackfillHandlerFactory,
		handlers.NewWorkerTakeHandlerFactory,
		handlers.NewWorkerTaskHandlerFactory,
		newWorkers,
	),
)

// ActorModule FX module with the actor providers
var ActorModule = fx.Module(
	"actor",
	fx.Provide(
		activity.NewTracker,
		provideA2AOptions,
		provideWaiter,
		provideChatOptions,
		actors.NewMuxServerSupFactory,
		actors.NewMuxServerFactory,
		actors.NewWorkflowSupervisorFactory,
		actors.NewWorkflowInstanceSupervisorFactory,
		actors.NewWorkflowHandlerFactory,
		actors.NewWorkflowFuncPoolFactory,
		actors.NewWorkflowFuncFactory,
		actors.NewPeerNoticesFactory,
		actors.NewWorkflowClaimActorFactory,
		actors.NewCronSchedulerFactory,
		actors.NewPackageSyncFactory,
		actors.NewEventTriggerFactory,
		actors.NewQueueTriggerFactory,
		actors.NewEmailReceiverFactory,
		actors.NewIdempotencyCleanerFactory,
		providePgListenerActorFactory,
		actors.NewSignalDispatcherActorFactory,
		actors.NewExecutionCleanerFactory,
		actors.NewConcurrencyQueueFactory,
		actors.NewWorkerTaskWatchFactory,
		actors.NewOpenRunWatchFactory,
		actors.NewOrphanCleanerFactory,
		actors.NewReplayRunnerFactory,
	),
)

// provideA2AOptions gives the published agents what they read from. The HTTP server fills in the rest.
func provideA2AOptions(
	graphs services.GraphService,
	workflows repositories.WorkflowRepository,
	journals repositories.JournalRepository,
	awakeables repositories.AwakeableRepository,
	waiting *runwait.Hub,
) a2aserver.Options {
	return a2aserver.Options{Graphs: graphs, Workflows: workflows, Journals: journals, Awakeables: awakeables, Waiting: waiting}
}

func provideWaiter(
	cfg *config.Config,
	hub *runwait.Hub,
	workflows repositories.WorkflowRepository,
	journals repositories.JournalRepository,
) *runwait.Waiter {
	return runwait.NewWaiter(hub, workflows, journals, cfg.Sync.MaxWait)
}

// provideChatOptions gives the chats what they read from. The HTTP server fills in the rest.
func provideChatOptions(
	graphs services.GraphService,
	workflows repositories.WorkflowRepository,
	runs repositories.AgentRepository,
	live *agents.Live,
) chatserver.Options {
	return chatserver.Options{Graphs: graphs, Workflows: workflows, Agents: runs, Live: live}
}

type pgListenerFactoryParams struct {
	fx.In
	Listener *postgres.PgListener `optional:"true"`
}

func providePgListenerActorFactory(p pgListenerFactoryParams) *actors.PgListenerActorFactory {
	if p.Listener == nil {
		return &actors.PgListenerActorFactory{}
	}
	return actors.NewPgListenerActorFactory(p.Listener)
}

type readinessHandlerParams struct {
	fx.In
	Pool      *pgxpool.Pool `optional:"true"`
	MySQL     *sql.DB       `optional:"true"`
	Readiness *readiness.Flag
	Tracker   *activity.Tracker
}

func provideReadinessHandlerFactory(p readinessHandlerParams) *handlers.ReadinessHandlerFactory {
	// A nil pool must stay a nil interface, or the handler would ping a nil pointer.
	var db handlers.DatabasePinger
	switch {
	case p.Pool != nil:
		db = p.Pool
	case p.MySQL != nil:
		db = handlers.SQLPinger{DB: p.MySQL}
	}
	if db != nil {
		db = handlers.NewIdlePinger(db, p.Tracker)
	}
	return handlers.NewReadinessHandlerFactory(db, p.Readiness)
}
