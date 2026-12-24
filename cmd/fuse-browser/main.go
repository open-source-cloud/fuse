// Command fuse-browser is the browser worker (ADR-0025, ADR-0037). It runs Chromium through
// Playwright and serves the browser/playwright package to a FUSE engine over HTTP, so the engine
// binary and image stay free of the browser.
package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/browser/egress"
	"github.com/open-source-cloud/fuse/internal/browser/playwright"
	"github.com/open-source-cloud/fuse/internal/browser/worker"
	"github.com/open-source-cloud/fuse/pkg/browser"
)

type config struct {
	Host string `env:"BROWSER_WORKER_HOST" envDefault:"0.0.0.0"`
	Port string `env:"BROWSER_WORKER_PORT" envDefault:"9100"`
	// PublicURL is the URL the engine uses to reach this worker.
	PublicURL string `env:"BROWSER_WORKER_PUBLIC_URL" envDefault:"http://localhost:9100"`
	// Token must match the engine's PACKAGE_WORKERS_TOKEN. The worker refuses to start without
	// one unless InsecureNoToken is set (local development only).
	Token           string `env:"BROWSER_WORKER_TOKEN"`
	InsecureNoToken bool   `env:"BROWSER_WORKER_INSECURE_NO_TOKEN"`
	// FuseURL and FuseAPIKey are used to register the package. Empty FuseURL skips registration.
	FuseURL    string `env:"FUSE_URL"`
	FuseAPIKey string `env:"FUSE_API_KEY"`

	PoolSize     int           `env:"BROWSER_POOL_SIZE" envDefault:"2"`
	RunTimeout   time.Duration `env:"BROWSER_RUN_TIMEOUT" envDefault:"2m"`
	StepTimeout  time.Duration `env:"BROWSER_STEP_TIMEOUT" envDefault:"15s"`
	BlockPrivate bool          `env:"BROWSER_BLOCK_PRIVATE_NETWORKS" envDefault:"true"`

	DriverDirectory string `env:"PLAYWRIGHT_DRIVER_PATH"`
	ExecutablePath  string `env:"BROWSER_EXECUTABLE_PATH"`

	// CDPURL and CDPToken point the worker at a browser that runs elsewhere, such as Cloudflare
	// Browser Run, instead of a local Chromium.
	CDPURL   string `env:"BROWSER_CDP_URL"`
	CDPToken string `env:"BROWSER_CDP_TOKEN"`
}

func main() {
	log.Logger = zerolog.New(os.Stdout).With().Timestamp().Logger()
	if err := run(); err != nil {
		log.Fatal().Err(err).Msg("browser worker stopped")
	}
}

func run() error {
	cfg, err := env.ParseAs[config]()
	if err != nil {
		return err
	}
	if cfg.Token == "" && !cfg.InsecureNoToken {
		return errors.New("BROWSER_WORKER_TOKEN is required; set BROWSER_WORKER_INSECURE_NO_TOKEN=true to run without one in local development")
	}
	if cfg.Token == "" {
		log.Warn().Msg("browser worker running without a token: anyone who can reach it can drive the browser")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	engineOpts := playwright.Options{DriverDirectory: cfg.DriverDirectory, ExecutablePath: cfg.ExecutablePath, Headless: true, CDPURL: cfg.CDPURL, CDPToken: cfg.CDPToken}
	if cfg.BlockPrivate {
		engineOpts.RequestCheck = browser.PublicRequestCheck()
	}
	// A remote browser does not dial from here, so the proxy only serves the local one.
	if cfg.BlockPrivate && cfg.CDPURL == "" {
		// The request check gives clear errors early; the egress proxy is what enforces the rule,
		// on the address each connection really dials (redirects and DNS rebinding included).
		proxy, err := egress.Start(browser.IsPublicAddr)
		if err != nil {
			return err
		}
		defer func() { _ = proxy.Close() }()
		engineOpts.Proxy = proxy.URL()
	}
	engine, err := playwright.New(engineOpts)
	if err != nil {
		return err
	}
	defer func() { _ = engine.Close() }()

	handler := worker.New(engine, worker.Config{
		Token:       cfg.Token,
		PoolSize:    cfg.PoolSize,
		RunTimeout:  cfg.RunTimeout,
		StepTimeout: cfg.StepTimeout,
		CheckURL:    browser.PublicURLCheck(cfg.BlockPrivate),
	})
	srv := &http.Server{
		Addr:              cfg.Host + ":" + cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      cfg.RunTimeout + 30*time.Second,
	}

	// Listen before registering, so the engine never points at a worker that is not up.
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	log.Info().Str("addr", srv.Addr).Int("poolSize", cfg.PoolSize).Bool("remoteBrowser", cfg.CDPURL != "").Msg("browser worker listening")

	if cfg.FuseURL != "" {
		go func() {
			client := &http.Client{Timeout: 15 * time.Second}
			if err := worker.Register(ctx, client, cfg.FuseURL, cfg.FuseAPIKey, cfg.PublicURL); err != nil && !errors.Is(err, context.Canceled) {
				log.Error().Err(err).Msg("browser package not registered")
			}
		}()
	}

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
