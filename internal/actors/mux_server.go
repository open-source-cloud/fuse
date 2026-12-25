package actors

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"ergo.services/ergo/meta"
	"github.com/gorilla/mux"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	httpSwagger "github.com/swaggo/http-swagger/v2"
	"github.com/swaggo/swag/v2"

	_ "github.com/open-source-cloud/fuse/docs" // Import generated docs
	"github.com/open-source-cloud/fuse/internal/a2aserver"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/chatserver"
	"github.com/open-source-cloud/fuse/internal/handlers"
	"github.com/open-source-cloud/fuse/internal/mcpserver"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/services"
)

// MuxServerFactory is a factory for creating MuxServer actors
type MuxServerFactory ActorFactory[*muxServer]

// muxServer is a mux server actor
type muxServer struct {
	act.Actor
	workers       *Workers
	config        *config.Config
	fuseMetrics   *metrics.FuseMetrics
	ergoCollector *metrics.ErgoNodeCollector
	apiKeys       services.APIKeyService
	tracker       *activity.Tracker
	agents        a2aserver.Options
	chats         chatserver.Options
}

// NewMuxServerFactory creates a new MuxServerFactory
func NewMuxServerFactory(workers *Workers, config *config.Config, fuseMetrics *metrics.FuseMetrics, apiKeys services.APIKeyService, tracker *activity.Tracker, agents a2aserver.Options, chats chatserver.Options) *MuxServerFactory {
	return &MuxServerFactory{
		Factory: func() gen.ProcessBehavior {
			return &muxServer{
				workers:     workers,
				config:      config,
				fuseMetrics: fuseMetrics,
				apiKeys:     apiKeys,
				tracker:     tracker,
				agents:      agents,
				chats:       chats,
			}
		},
	}
}

// Init initializes the mux server
func (m *muxServer) Init(_ ...any) error {
	m.Log().Info("starting mux server")

	// Register the Ergo node collector now that the node is available.
	m.ergoCollector = metrics.NewErgoNodeCollector(m.Node())
	m.ergoCollector.RegisterWith(m.fuseMetrics.Registry())

	muxRouter := mux.NewRouter()
	muxRouter.Use(handlers.NewActivityMiddleware(m.tracker))
	if m.config.APIAuth.Enabled {
		muxRouter.Use(handlers.NewAPIKeyMiddleware(m.apiKeys))
		m.Log().Info("API key authentication enabled for /v1 routes")
	} else if m.config.Server.Host != "127.0.0.1" {
		m.Log().Warning("API key authentication is disabled (API_AUTH_ENABLED=false); do not expose this server publicly")
	}

	// /metrics — Prometheus scrape endpoint
	if m.config.Metrics.EndpointEnabled {
		muxRouter.Handle("/metrics", promhttp.HandlerFor(
			prometheus.Gatherers{m.fuseMetrics.Registry(), metrics.NewRuntimeRegistry()},
			promhttp.HandlerOpts{EnableOpenMetrics: true},
		)).Methods(http.MethodGet)
	}

	// create routes
	for _, worker := range m.workers.GetAll() {
		if err := m.createWorkerPool(worker, muxRouter); err != nil {
			m.Log().Error("unable to create route for %s: %s", worker.Name, err)
			return err
		}
	}

	// /mcp: MCP server for AI agents. Tools call back into this router, so they get the same
	// auth, validation and error codes as the REST API.
	if m.config.MCP.Enabled {
		muxRouter.Handle(handlers.MCPPath, mcpserver.NewHandler(muxRouter, m.config.APIAuth.Enabled))
		m.Log().Info("MCP server available at %s", handlers.MCPPath)
	}

	// /a2a/{schemaID}: workflows whose schema publishes them as an agent. Calls that change
	// something go back into this router, as the MCP tools do.
	if m.config.A2A.Enabled {
		m.agents.API = muxRouter
		m.agents.KeysRequired = m.config.APIAuth.Enabled
		m.agents.MaxWait = m.config.A2A.MaxWait
		m.agents.BaseURL = m.publicBaseURL
		a2aserver.Register(muxRouter, handlers.A2APath, m.agents)
		m.Log().Info("workflows published as agents are available under %s", handlers.A2APath)
	}

	// /v1/chat/{schemaID}: people and apps talk to the agents of a workflow (ADR-0072).
	m.chats.API = muxRouter
	m.chats.DefaultEnvironment = m.config.Environment
	chatserver.Register(muxRouter, handlers.ChatPath, m.chats)

	// When FUSE is hosted under a reverse-proxy path prefix (e.g. /fuse), the /docs redirect and
	// the Swagger UI spec URL must carry that prefix or the browser drops it. The prefix comes from
	// the proxy's X-Forwarded-Prefix header when set, else SERVER_BASE_PATH.
	configuredBasePath := strings.TrimRight(m.config.Server.BasePath, "/")
	// Serve OpenAPI doc.json from the swag/v2 registry and Swagger UI. The build-time spec carries a
	// fixed @host (localhost:9090); rewrite host/schemes/basePath from the incoming request so the
	// UI's "Try it out" targets whatever environment actually serves the docs (local, behind a
	// reverse proxy, or a production domain) without rebuilding the spec.
	muxRouter.HandleFunc("/docs/doc.json", func(w http.ResponseWriter, r *http.Request) {
		spec := swag.GetSwagger("swagger")
		if spec == nil {
			http.Error(w, "swagger spec not found", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(patchSwaggerServer(spec.ReadDoc(), r, configuredBasePath)))
	})
	muxRouter.HandleFunc("/docs", func(w http.ResponseWriter, r *http.Request) {
		prefix := strings.TrimRight(r.Header.Get("X-Forwarded-Prefix"), "/")
		if prefix == "" {
			prefix = configuredBasePath
		}
		http.Redirect(w, r, prefix+"/docs/index.html", http.StatusMovedPermanently) //nolint:gosec // the prefix comes from the reverse proxy
	})
	// The UI loads its spec relatively ("doc.json" resolves under <prefix>/docs/) so it works
	// behind any prefix; a configured base path makes it explicit/absolute.
	specURL := "doc.json"
	if configuredBasePath != "" {
		specURL = configuredBasePath + "/docs/doc.json"
	}
	muxRouter.PathPrefix("/docs/").Handler(httpSwagger.Handler(httpSwagger.URL(specURL)))
	m.Log().Info("swagger documentation available at /docs or /docs/index.html")

	// create and spawn a web server meta-process
	port, err := strconv.ParseUint(m.config.Server.Port, 10, 16)
	if err != nil {
		m.Log().Error("server port must be a number up to 65535: %s", err)
		return err
	}

	serverOptions := meta.WebServerOptions{
		Port:        uint16(port),
		Host:        m.config.Server.Host,
		Handler:     muxRouter,
		CertManager: m.Node().CertManager(),
	}

	webserver, err := meta.CreateWebServer(serverOptions)
	if err != nil {
		m.Log().Error("unable to create Web server meta-process: %s", err)
		panic(err)
	}

	webServerID, err := m.SpawnMeta(webserver, gen.MetaOptions{})
	if err != nil {
		m.Log().Error("unable to spawn Web server meta-process: %s", err)
		panic(err)
	}

	httpProtocol := "http"
	m.Log().Info("started web server %s: use %s://%s:%d/", webServerID, httpProtocol, serverOptions.Host, serverOptions.Port)
	m.Log().Debug("you may check it with command below:")
	m.Log().Debug("$ curl -k %s://%s:%d/health", httpProtocol, serverOptions.Host, serverOptions.Port)

	return nil
}

// createWorkerPool creates a worker pool for a given route
func (m *muxServer) createWorkerPool(webWorker WebWorker, mux *mux.Router) error {
	workerPool := handlers.NewPoolHandler(meta.WebHandlerOptions{
		Worker:         webWorker.PoolConfig.Name,
		RequestTimeout: webWorker.Timeout,
	})

	workerPoolID, err := m.SpawnMeta(workerPool, gen.MetaOptions{})
	if err != nil {
		m.Log().Error("unable to spawn WebHandler meta-process: %s", err)
		return err
	}

	m.Log().Debug("started worker pool %s to serve %s (meta-process: %s)", webWorker.PoolConfig.Name, webWorker.Pattern, workerPoolID)

	handler := handlers.NewLaterMiddleware(workerPool)
	if webWorker.MaxBody > 0 {
		handler = handlers.NewBodyLimitMiddleware(webWorker.MaxBody)(handler)
	}
	if slices.Contains(webWorker.Methods, handlers.MethodQuery) {
		handler = handlers.QueryAsPost(handler)
	}
	mux.Handle(webWorker.Pattern, handler)

	return nil
}

// patchSwaggerServer rewrites the host, schemes, and basePath of a Swagger 2.0 spec from the
// incoming request so the served doc.json reflects the environment actually serving it rather
// than the build-time @host. It honors the standard reverse-proxy forwarding headers
// (X-Forwarded-Host / X-Forwarded-Proto / X-Forwarded-Prefix) and falls back to the request Host,
// the request's TLS state, and the configured base path. If the document is not the expected
// JSON object shape it is returned unchanged.
func patchSwaggerServer(doc string, r *http.Request, configuredBasePath string) string {
	var spec map[string]any
	if err := json.Unmarshal([]byte(doc), &spec); err != nil {
		return doc
	}

	scheme, host, prefix := servedAt(r, configuredBasePath)
	if host != "" {
		spec["host"] = host
	}
	spec["schemes"] = []string{scheme}
	if prefix == "" {
		prefix = "/"
	}
	spec["basePath"] = prefix

	patched, err := json.Marshal(spec)
	if err != nil {
		return doc
	}
	return string(patched)
}

// publicBaseURL is the address of the engine for whoever made the request: PUBLIC_URL when it is
// set, else what the proxy headers and the request say.
func (m *muxServer) publicBaseURL(r *http.Request) string {
	if public := strings.TrimRight(m.config.Server.PublicURL, "/"); public != "" {
		return public
	}
	scheme, host, prefix := servedAt(r, strings.TrimRight(m.config.Server.BasePath, "/"))
	return scheme + "://" + host + prefix
}

// servedAt returns the scheme, host and path prefix the caller used, from the reverse proxy's
// forwarding headers when there are any.
func servedAt(r *http.Request, configuredBasePath string) (scheme, host, prefix string) {
	host = firstForwardedValue(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = r.Host
	}
	scheme = firstForwardedValue(r.Header.Get("X-Forwarded-Proto"))
	if scheme == "" {
		scheme = "http"
		if r.TLS != nil {
			scheme = "https"
		}
	}
	prefix = strings.TrimRight(firstForwardedValue(r.Header.Get("X-Forwarded-Prefix")), "/")
	if prefix == "" {
		prefix = configuredBasePath
	}
	return scheme, host, prefix
}

// firstForwardedValue returns the first entry of a possibly comma-separated forwarding header
// value (proxies may append a list, e.g. "a.example.com, b.internal"), trimmed of whitespace.
func firstForwardedValue(v string) string {
	if v == "" {
		return ""
	}
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}
