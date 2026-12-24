package di

import (
	"context"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/functions/telegram"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"go.uber.org/fx"
)

func bindSchemaReplicationPublisher(lc fx.Lifecycle, node gen.Node, pub *services.ErgoSchemaUpsertPublisher) {
	lc.Append(fx.Hook{
		OnStart: func(_ context.Context) error {
			pub.BindNode(node)
			return nil
		},
	})
}

// provideTelegramWebhookSync sets Telegram webhooks when schemas are saved (issue #158).
func provideTelegramWebhookSync(cfg *config.Config, store secrets.SecretStore) services.TelegramWebhookSync {
	return services.NewTelegramWebhookSync(telegram.NewWebhookClient(""), store, cfg.Server.PublicURL, cfg.Environment)
}

func provideGraphService(
	repo repositories.GraphRepository,
	registry packages.Registry,
	publisher services.SchemaUpsertPublisher,
	contracts *contract.Checker,
) services.GraphService {
	return services.NewGraphService(repo, registry, publisher, services.WithContracts(contracts))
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

// ServicesModule provides the services for the application
var ServicesModule = fx.Module(
	"services",
	fx.Provide(
		services.NewErgoSchemaUpsertPublisher,
		fx.Annotate(
			func(p *services.ErgoSchemaUpsertPublisher) services.SchemaUpsertPublisher { return p },
			fx.As(new(services.SchemaUpsertPublisher)),
		),
		contract.NewChecker,
		provideGraphService,
		services.NewPackageService,
		services.NewOpenAPIImportService,
		services.NewEnvironmentService,
		services.NewCredentialService,
		services.NewAPIKeyService,
		services.NewDataModelService,
		services.NewDataTableService,
		services.NewGraphQLService,
		services.NewWorkflowAcceptor,
		provideTelegramWebhookSync,
		provideFailureNotifier,
	),
	fx.Invoke(bindSchemaReplicationPublisher),
)
