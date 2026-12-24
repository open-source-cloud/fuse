package di

import (
	"context"

	"ergo.services/ergo/gen"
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
		provideTelegramWebhookSync,
	),
	fx.Invoke(bindSchemaReplicationPublisher),
)
