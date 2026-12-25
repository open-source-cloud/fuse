// Package app FUSE Application package
package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/readiness"
	"github.com/open-source-cloud/fuse/internal/tracing"

	"ergo.services/application/observer"
	"ergo.services/ergo"
	"ergo.services/ergo/gen"
	"ergo.services/registrar/etcd"
	"github.com/open-source-cloud/fuse/internal/actors"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/logging"
	"github.com/rs/zerolog/log"
)

// PackagesReady is a marker type signaling that internal packages have been
// registered in the package registry. NewApp depends on this so that actors
// spawned during ergo node startup can resolve package metadata.
type PackagesReady struct{}

// NewApp creates a new FUSE application, in the context of the FX dependency injection engine and the Ergo framework.
// It depends on PackagesReady to ensure internal packages are registered
// before the ergo node and its actors start.
func NewApp(
	cfg *config.Config,
	workflowSup *actors.WorkflowSupervisorFactory,
	serverSup *actors.MuxServerSupFactory,
	peerNotices *actors.PeerNoticesFactory,
	claimActor *actors.WorkflowClaimActorFactory,
	pgListenerActor *actors.PgListenerActorFactory,
	signalDispatcher *actors.SignalDispatcherActorFactory,
	executionCleaner *actors.ExecutionCleanerFactory,
	concurrencyQueue *actors.ConcurrencyQueueFactory,
	workerTaskWatch *actors.WorkerTaskWatchFactory,
	openRunWatch *actors.OpenRunWatchFactory,
	orphanCleaner *actors.OrphanCleanerFactory,
	replayRunner *actors.ReplayRunnerFactory,
	cronScheduler *actors.CronSchedulerFactory,
	eventTrigger *actors.EventTriggerFactory,
	queueTrigger *actors.QueueTriggerFactory,
	emailReceiver *actors.EmailReceiverFactory,
	packageSync *actors.PackageSyncFactory,
	idempotencyCleaner *actors.IdempotencyCleanerFactory,
	tracingProvider *tracing.Provider,
	_ PackagesReady,
	readinessFlag *readiness.Flag,
) (gen.Node, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	var options gen.NodeOptions
	options.ShutdownTimeout = cfg.Params.ShutdownTimeout

	apps := make([]gen.ApplicationBehavior, 0, 2)
	apps = append(apps, &Fuse{
		config:             cfg,
		workflowSup:        workflowSup,
		serverSup:          serverSup,
		peerNotices:        peerNotices,
		claimActor:         claimActor,
		pgListenerActor:    pgListenerActor,
		signalDispatcher:   signalDispatcher,
		executionCleaner:   executionCleaner,
		concurrencyQueue:   concurrencyQueue,
		workerTaskWatch:    workerTaskWatch,
		openRunWatch:       openRunWatch,
		orphanCleaner:      orphanCleaner,
		replayRunner:       replayRunner,
		cronScheduler:      cronScheduler,
		eventTrigger:       eventTrigger,
		queueTrigger:       queueTrigger,
		emailReceiver:      emailReceiver,
		packageSync:        packageSync,
		idempotencyCleaner: idempotencyCleaner,
		tracingProvider:    tracingProvider,
		readinessFlag:      readinessFlag,
	})
	if cfg.Params.ActorObserver {
		apps = append(apps, observer.CreateApp(observer.Options{}))
	}
	options.Applications = apps

	// disable default logger to get rid of multiple logging to the os.Stdout
	options.Log.DefaultLogger.Disable = true
	options.Log.Level = parseLogLevel(cfg.Params.LogLevel)

	// add logger to the node
	logger, err := logging.ErgoLogger()
	if err != nil {
		panic(fmt.Errorf("failed to create ergo logger: %w", err))
	}
	options.Log.Loggers = append(options.Log.Loggers, gen.Logger{Name: "zerolog", Logger: logger})

	nodeName, err := buildNodeName(cfg)
	if err != nil {
		return nil, err
	}
	if options.Network, err = networkOptions(cfg, nodeName); err != nil {
		return nil, err
	}

	node, err := ergo.StartNode(nodeName, options)
	if err != nil {
		return nil, err
	}

	return node, nil
}

// networkOptions opens the ergo network when this node connects to others directly.
func networkOptions(cfg *config.Config, nodeName gen.Atom) (gen.NetworkOptions, error) {
	var network gen.NetworkOptions
	if !cfg.Cluster.ConnectsNodes() {
		network.Mode = gen.NetworkModeDisabled
		log.Info().Str("node", string(nodeName)).Bool("cluster", cfg.Cluster.Enabled).Msg("starting without connections to other nodes")
		return network, nil
	}
	if err := cluster.RegisterTypes(); err != nil {
		return network, fmt.Errorf("failed to register cluster messages: %w", err)
	}
	mode := cfg.Cluster.DiscoveryModeNormalized()
	network.Mode = gen.NetworkModeEnabled
	network.Cookie = cfg.Cluster.Cookie
	network.Acceptors = []gen.AcceptorOptions{{Host: "0.0.0.0", Port: cfg.Cluster.AcceptorPort}}
	if mode == config.ClusterDiscoveryModeEtcd {
		reg, err := newEtcdRegistrar(cfg)
		if err != nil {
			return network, err
		}
		network.Registrar = reg
	}
	log.Info().Str("node", string(nodeName)).Uint16("port", cfg.Cluster.AcceptorPort).Str("discovery", mode).Msg("starting in cluster mode")
	return network, nil
}

func buildNodeName(cfg *config.Config) (gen.Atom, error) {
	if !cfg.Cluster.ConnectsNodes() {
		return "fuse@localhost", nil
	}
	if cfg.Cluster.FindsNodesByAddress() {
		host, err := cluster.AdvertiseHost(&cfg.Cluster)
		return gen.Atom(cluster.NodeNameAt(host)), err
	}
	if strings.Contains(cfg.Cluster.NodeName, "@") {
		return gen.Atom(cfg.Cluster.NodeName), nil
	}
	podName, podIP := os.Getenv("POD_NAME"), os.Getenv("POD_IP")
	if podName != "" && cfg.Cluster.HeadlessServiceFQDN != "" {
		return gen.Atom(fmt.Sprintf("fuse-%s@%s.%s", podName, podName, cfg.Cluster.HeadlessServiceFQDN)), nil
	}
	if podName != "" && podIP != "" {
		return gen.Atom(fmt.Sprintf("fuse-%s@%s", podName, podIP)), nil
	}
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		log.Warn().Err(err).Msg("failed to get hostname, falling back to localhost for node name")
		hostname = "localhost"
	}
	return gen.Atom("fuse@" + hostname), nil
}

func newEtcdRegistrar(cfg *config.Config) (gen.Registrar, error) {
	opts := etcd.Options{
		Cluster:            cfg.Cluster.EtcdCluster,
		Endpoints:          cfg.Cluster.EtcdEndpointsList(),
		Username:           cfg.Cluster.EtcdUsername,
		Password:           cfg.Cluster.EtcdPassword,
		InsecureSkipVerify: cfg.Cluster.EtcdInsecureSkipVerify,
	}
	if cfg.Cluster.EtcdLeaseTTL > 0 {
		opts.LeaseTTL = cfg.Cluster.EtcdLeaseTTL
	}
	return etcd.Create(opts)
}

// Fuse the FUSE application
type Fuse struct {
	config             *config.Config
	workflowSup        *actors.WorkflowSupervisorFactory
	serverSup          *actors.MuxServerSupFactory
	peerNotices        *actors.PeerNoticesFactory
	claimActor         *actors.WorkflowClaimActorFactory
	pgListenerActor    *actors.PgListenerActorFactory
	signalDispatcher   *actors.SignalDispatcherActorFactory
	executionCleaner   *actors.ExecutionCleanerFactory
	concurrencyQueue   *actors.ConcurrencyQueueFactory
	workerTaskWatch    *actors.WorkerTaskWatchFactory
	openRunWatch       *actors.OpenRunWatchFactory
	orphanCleaner      *actors.OrphanCleanerFactory
	replayRunner       *actors.ReplayRunnerFactory
	cronScheduler      *actors.CronSchedulerFactory
	eventTrigger       *actors.EventTriggerFactory
	queueTrigger       *actors.QueueTriggerFactory
	emailReceiver      *actors.EmailReceiverFactory
	packageSync        *actors.PackageSyncFactory
	idempotencyCleaner *actors.IdempotencyCleanerFactory
	tracingProvider    *tracing.Provider
	readinessFlag      *readiness.Flag
	node               gen.Node
}

// Load invoked on loading application using the method ApplicationLoad of gen.Node interface.
func (app *Fuse) Load(node gen.Node, _ ...any) (gen.ApplicationSpec, error) {
	app.node = node

	// Use the maximum allowed init timeout for application group members
	// (3× DefaultRequestTimeout = 15s). The default 5s is too tight for
	// CI runners where 3 nodes start concurrently and contend for resources.
	opts := gen.ProcessOptions{InitTimeout: gen.DefaultRequestTimeout * 3}

	group := []gen.ApplicationMemberSpec{
		{
			Name:    actornames.WorkflowSupervisorName,
			Factory: app.workflowSup.Factory,
			Options: opts,
		},
		{
			Name:    actornames.MuxServerSupName,
			Factory: app.serverSup.Factory,
			Options: opts,
		},
		{
			Name:    actornames.ReplayRunnerName,
			Factory: app.replayRunner.Factory,
			Options: opts,
		},
		{
			Name:    actornames.CronSchedulerName,
			Factory: app.cronScheduler.Factory,
			Options: opts,
		},
		{
			Name:    actornames.EventTriggerName,
			Factory: app.eventTrigger.Factory,
			Options: opts,
		},
		{
			Name:    actornames.QueueTriggerName,
			Factory: app.queueTrigger.Factory,
			Options: opts,
		},
		{
			Name:    actornames.EmailReceiverName,
			Factory: app.emailReceiver.Factory,
			Options: opts,
		},
		{
			Name:    actornames.ConcurrencyQueueName,
			Factory: app.concurrencyQueue.Factory,
			Options: opts,
		},
		{
			Name:    actornames.WorkerTaskWatchName,
			Factory: app.workerTaskWatch.Factory,
			Options: opts,
		},
		{
			Name:    actornames.OpenRunWatchName,
			Factory: app.openRunWatch.Factory,
			Options: opts,
		},
	}
	if app.idempotencyCleaner.Factory != nil {
		group = append(group, gen.ApplicationMemberSpec{
			Name:    actornames.IdempotencyCleanerName,
			Factory: app.idempotencyCleaner.Factory,
			Options: opts,
		})
	}
	if app.signalDispatcher.Factory != nil {
		group = append(group, gen.ApplicationMemberSpec{
			Name:    actornames.SignalDispatcherActorName,
			Factory: app.signalDispatcher.Factory,
			Options: opts,
		})
	}
	if app.config.Cluster.Enabled {
		group = append(group, gen.ApplicationMemberSpec{
			Name:    actornames.PeerNoticesName,
			Factory: app.peerNotices.Factory,
			Options: opts,
		})
	}
	if app.executionCleaner.Factory != nil {
		group = append(group, gen.ApplicationMemberSpec{
			Name:    actornames.ExecutionCleanerName,
			Factory: app.executionCleaner.Factory,
			Options: opts,
		})
	}
	if app.orphanCleaner.Factory != nil {
		group = append(group, gen.ApplicationMemberSpec{
			Name:    actornames.OrphanCleanerName,
			Factory: app.orphanCleaner.Factory,
			Options: opts,
		})
	}
	if app.config.HA.Enabled {
		group = append(group, gen.ApplicationMemberSpec{
			Name:    actornames.WorkflowClaimActorName,
			Factory: app.claimActor.Factory,
			Options: opts,
		}, gen.ApplicationMemberSpec{
			Name:    actornames.PackageSyncName,
			Factory: app.packageSync.Factory,
			Options: opts,
		})
		if app.pgListenerActor.Factory != nil {
			group = append(group, gen.ApplicationMemberSpec{
				Name:    actornames.PgListenerActorName,
				Factory: app.pgListenerActor.Factory,
				Options: opts,
			})
		}
	}

	return gen.ApplicationSpec{
		Name:        actornames.FuseApplicationName,
		Description: "FUSE application",
		Group:       group,
		Mode:        gen.ApplicationModeTemporary,
		Tags:        []gen.Atom{"v0.1.0"},
		LogLevel:    parseLogLevel(app.config.Params.LogLevel),
	}, nil
}

// Start invoked once the application started
func (app *Fuse) Start(_ gen.ApplicationMode) {
	// Mark application as ready — all group actors are running at this point.
	app.readinessFlag.SetReady()

	// Trigger workflow recovery for any in-progress workflows from a previous run
	recoverMsg := messaging.Message{Type: messaging.RecoverWorkflows}
	if err := app.node.Send(gen.Atom(actornames.WorkflowSupervisorName), recoverMsg); err != nil {
		log.Error().Err(err).Msg("failed to send workflow recovery message")
	}
}

const telemetryShutdownTimeout = 5 * time.Second

// Terminate invoked once the application stopped
func (app *Fuse) Terminate(_ error) {
	// A collector that does not answer must not hold the shutdown.
	ctx, cancel := context.WithTimeout(context.Background(), telemetryShutdownTimeout)
	defer cancel()
	if err := app.tracingProvider.Shutdown(ctx); err != nil {
		log.Error().Err(err).Msg("failed to shutdown OTel tracing provider")
	}
	log.Info().Msg("FUSE application terminated")
}

func parseLogLevel(s string) gen.LogLevel {
	switch strings.ToLower(s) {
	case "trace":
		return gen.LogLevelTrace
	case "debug":
		return gen.LogLevelDebug
	case "info":
		return gen.LogLevelInfo
	case "warning":
		return gen.LogLevelWarning
	case "error":
		return gen.LogLevelError
	case "panic":
		return gen.LogLevelPanic
	case "disabled":
		return gen.LogLevelDisabled
	case "system":
		return gen.LogLevelSystem
	default:
		return gen.LogLevelDefault
	}
}
