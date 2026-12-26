// Package di dependency injection
package di

import (
	"context"
	"fmt"
	"os"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/agentworkflows"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"

	"github.com/open-source-cloud/fuse/internal/app"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/logging"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/functions/a2a"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ocr"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ssh"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/open-source-cloud/fuse/internal/readiness"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/tracing"
	"github.com/rs/zerolog"
	"go.uber.org/fx"
)

func providePackageRegistration(pkgSvc services.PackageService) (app.PackagesReady, error) {
	if err := pkgSvc.RegisterInternalPackages(); err != nil {
		return app.PackagesReady{}, fmt.Errorf("failed to register internal packages: %w", err)
	}
	return app.PackagesReady{}, nil
}

// CommonModule FX module with base common providers
var CommonModule = fx.Module(
	"common",
	fx.Provide(
		// configs, loggers, cli
		logging.NewAppLogger,
		config.Instance,
		metrics.NewFuseMetrics,
		tracing.NewProvider,
	),
	fx.Invoke(func(_ zerolog.Logger) {
		// forces the initialization of the zerolog.Logger dependency
	}),
)

// PackageModule FX module with the package providers
var PackageModule = fx.Module(
	"package",
	fx.Provide(
		packages.NewPackageRegistry,
		func() *agents.Live { return &agents.Live{} },
		agentworkflows.NewStore,
		func(s *agentworkflows.Store) ai.WorkflowStore { return s },
		provideInternalPackages,
		providePackageRegistration,
	),
	fx.Invoke(closeSQLPoolsOnStop),
	fx.Invoke(pushMetrics),
	fx.Invoke(blockInternalDatabaseForSQL),
	fx.Invoke(func(cfg *config.Config) error {
		opts := transport.HTTPOptions{
			Timeout:      cfg.Workers.Timeout,
			Token:        cfg.Workers.Token,
			AllowedHosts: cfg.Workers.AllowedHosts,
		}
		if err := opts.Validate(); err != nil {
			return err
		}
		transport.ConfigureHTTP(opts)
		return nil
	}),
)

// provideInternalPackages builds the internal packages with the engine services and package settings they use.
func provideInternalPackages(
	providers llm.Registry,
	registry packages.Registry,
	fuseMetrics *metrics.FuseMetrics,
	objects objectstore.ObjectStore,
	credentials services.CredentialService,
	secretStore secrets.SecretStore,
	approvals repositories.ApprovalRepository,
	agentRuns repositories.AgentRepository,
	live *agents.Live,
	agentWorkflows *agentworkflows.Store,
	dataModels *datamodel.Registry,
	workerTasks *services.WorkerTaskService,
	cfg *config.Config,
) packages.InternalPackages {
	return packages.NewInternalWithOptions(providers, registry, fuseMetrics, packages.InternalOptions{
		ObjectStore:    objects,
		MaxFileSize:    int64(cfg.Files.MaxSizeMB) << 20,
		MaxStreamSize:  int64(cfg.Files.MaxStreamSizeMB) << 20,
		Credentials:    credentials,
		Secrets:        secretStore,
		Approvals:      approvals,
		Agents:         agentRuns,
		Live:           live,
		AgentWorkflows: agentWorkflows,
		DataModels:     dataModels,
		WorkerTasks:    workerTasks,
		PublicURL:      cfg.Server.PublicURL,
		Cloud: cloud.Options{
			AllowAmbientCredentials: cfg.Cloud.AllowAmbientCredentials,
			MaxObjectBytes:          cfg.Cloud.MaxObjectBytes,
			Timeout:                 cfg.Cloud.Timeout,
		},
		A2A: a2a.Options{AllowedPrivateNetworks: cfg.A2A.AllowedPrivateNetworks},
		SSH: ssh.Options{
			Conn:           sshconn.Options{AllowedPrivateNetworks: cfg.SSH.AllowedPrivateNetworks},
			AllowedHosts:   cfg.SSH.ExecAllowedHosts,
			MaxTimeout:     cfg.SSH.ExecMaxTimeout,
			MaxOutputBytes: cfg.SSH.ExecMaxOutputBytes,
		},
		PDF: pdf.Options{
			Timeout:       cfg.PDF.Timeout,
			MaxMemoryMB:   cfg.PDF.MaxMemoryMB,
			MaxConcurrent: cfg.PDF.MaxConcurrent,
		},
		OCR: ocr.Options{
			TesseractPath: cfg.OCR.TesseractPath,
			Timeout:       cfg.OCR.Timeout,
			MaxConcurrent: cfg.OCR.MaxConcurrent,
		},
		Media: media.Options{
			FFmpegPath:    cfg.Media.FFmpegPath,
			FFprobePath:   cfg.Media.FFprobePath,
			Timeout:       cfg.Media.Timeout,
			MaxConcurrent: cfg.Media.MaxConcurrent,
			Threads:       cfg.Media.Threads,
			MaxMemoryMB:   cfg.Media.MaxMemoryMB,
			MaxDiskMB:     cfg.Media.MaxDiskMB,
			MaxDuration:   cfg.Media.MaxDuration,
			BrowserURL:    cfg.Media.BrowserURL,
			BrowserToken:  cfg.Media.BrowserToken,
			BrowserTabs:   cfg.Media.BrowserTabs,
		},
	})
}

// blockInternalDatabaseForSQL makes the sql package refuse the engine's own database, so a
// workflow can never read or change schemas, runs, credentials or API keys through sql/query or
// sql/exec. Databases the operator names in SQL_ALLOWED_DATABASES may share its MySQL server.
func blockInternalDatabaseForSQL(cfg *config.Config) {
	sqlpkg.BlockInternalDatabases(cfg.Database.PostgresDSN, cfg.Database.MySQLDSN, os.Getenv("DATABASE_URL"))
	sqlpkg.AllowDatabases(cfg.SQL.AllowedDatabases...)
}

// pushMetrics sends the metrics over OTLP when that is configured.
func pushMetrics(lc fx.Lifecycle, cfg *config.Config, fuseMetrics *metrics.FuseMetrics) error {
	pusher, err := metrics.NewPusher(cfg, fuseMetrics)
	if err != nil {
		return err
	}
	lc.Append(fx.Hook{OnStop: pusher.Shutdown})
	return nil
}

// closeSQLPoolsOnStop closes the sql package's connection pools on shutdown.
func closeSQLPoolsOnStop(lc fx.Lifecycle) {
	lc.Append(fx.Hook{OnStop: func(context.Context) error { return sqlpkg.CloseDefaultPools() }})
}

// FuseAppModule FX module with the FUSE application providers
var FuseAppModule = fx.Module(
	"fuse_app",
	fx.Provide(
		readiness.NewFlag,
		app.NewApp,
	),
	fx.Invoke(stopNodeOnStop),
)

// AllModules FX module with the complete application + base providers
var AllModules = fx.Options(
	CommonModule,
	LLMModule,
	SecretsModule,
	PackageModule,
	DatabaseModule,
	ObjectStoreModule,
	IdempotencyModule,
	ConcurrencyModule,
	EventsModule,
	RepoModule,
	ServicesModule,
	WorkerModule,
	ActorModule,
	FuseAppModule,
	fx.WithLogger(logging.NewFxLogger()),
)

// Run runs the FX dependency injection engine
func Run(module ...fx.Option) {
	fx.New(module...).Run()
}
