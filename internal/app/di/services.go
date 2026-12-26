package di

import (
	"context"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/handlers"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/functions/telegram"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/testset"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"go.uber.org/fx"
)

// provideTelegramWebhookSync sets Telegram webhooks when schemas are saved (issue #158).
func provideTelegramWebhookSync(cfg *config.Config, store secrets.SecretStore) services.TelegramWebhookSync {
	return services.NewTelegramWebhookSync(telegram.NewWebhookClient(""), store, cfg.Server.PublicURL, cfg.Environment)
}

func provideGraphService(
	repo repositories.GraphRepository,
	registry packages.Registry,
	contracts *contract.Checker,
) services.GraphService {
	return services.NewGraphService(repo, registry, services.WithContracts(contracts))
}

// provideFailureNotifier sends the notices about failed workflows (ADR-0057). Its stop hook runs after
// the actors stop, since they depend on it, and before the database pool closes.
func provideFailureNotifier(
	lc fx.Lifecycle,
	cfg *config.Config,
	failures repositories.FailureRepository,
	workflows repositories.WorkflowRepository,
	registry packages.Registry,
	store secrets.SecretStore,
	tracker *activity.Tracker,
) (services.FailureNotifier, error) {
	notifier, err := services.NewFailureNotifier(services.FailureNotifierOptions{
		Failures: failures, Workflows: workflows, Packages: registry, Secrets: store,
		DefaultNotify: cfg.Failure.Notify, Environment: cfg.Environment, PublicURL: cfg.Server.PublicURL,
		Skip: tracker.Skip,
	})
	if err != nil {
		return nil, err
	}
	lc.Append(fx.Hook{
		OnStart: func(context.Context) error { notifier.Start(); return nil },
		OnStop:  notifier.Stop,
	})
	return notifier, nil
}

// provideRunEndNotifier tells other systems that a run ended (ADR-0099). Its stop hook runs when that
// of the failure notices does.
func provideRunEndNotifier(
	lc fx.Lifecycle,
	cfg *config.Config,
	ends repositories.RunEndRepository,
	workflows repositories.WorkflowRepository,
	store secrets.SecretStore,
	tracker *activity.Tracker,
) (services.RunEndNotifier, error) {
	notifier, err := services.NewRunEndNotifier(services.RunEndNotifierOptions{
		Ends: ends, Workflows: workflows, Secrets: store,
		EngineNotify: cfg.RunEnd.Notify, Environment: cfg.Environment, Skip: tracker.Skip,
	})
	if err != nil {
		return nil, err
	}
	lc.Append(fx.Hook{
		OnStart: func(context.Context) error { notifier.Start(); return nil },
		OnStop:  notifier.Stop,
	})
	return notifier, nil
}

// provideTestSets runs AI steps on saved examples (ADR-0083). Its stop hook runs before the database
// pool closes, so a run in progress is left for another replica.
func provideTestSets(
	lc fx.Lifecycle,
	cfg *config.Config,
	store repositories.TestSetRepository,
	objects objectstore.ObjectStore,
	graphs services.GraphService,
	registry packages.Registry,
	secretStore secrets.SecretStore,
	tracker *activity.Tracker,
	_ app.PackagesReady,
) handlers.TestSetService {
	service := testset.NewService(testset.Params{
		Store: store, Objects: objects, Graphs: graphs, Packages: registry, Secrets: secretStore,
		Environment: cfg.Environment, Activity: tracker,
	})
	lc.Append(fx.Hook{
		OnStart: func(context.Context) error { service.Start(); return nil },
		OnStop:  service.Stop,
	})
	return service
}

// ServicesModule provides the services for the application
var ServicesModule = fx.Module(
	"services",
	fx.Provide(
		contract.NewChecker,
		provideGraphService,
		services.NewPackageService,
		services.NewPackageRemover,
		services.NewOpenAPIImportService,
		services.NewEnvironmentService,
		services.NewCredentialService,
		services.NewAPIKeyService,
		runwait.NewHub,
		services.NewWorkerTaskService,
		services.NewScheduleService,
		services.NewSchemaSwitch,
		services.NewDataModelService,
		services.NewDataTableService,
		services.NewGraphQLService,
		services.NewAcceptedWorkflows,
		services.NewWorkflowAcceptor,
		services.NewReplayService,
		provideTelegramWebhookSync,
		provideFailureNotifier,
		provideRunEndNotifier,
		provideTestSets,
	),
)
