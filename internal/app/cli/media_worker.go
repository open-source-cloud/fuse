package cli

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/app/di"
	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

func newMediaWorkerCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "media-worker",
		Short: "Make the videos, sounds and images of engines on other machines",
		Long: "Does the work of the fuse/pkg/media nodes of the engines that have its address in MEDIA_WORKER_URL. " +
			"It needs FFmpeg, MEDIA_WORKER_TOKEN and the object store of the engine, and no database. " +
			"Run one copy: the work in progress is in its memory.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return runMediaWorker(ctx, config.Instance())
		},
	}
}

// runMediaWorker serves until ctx ends. First it stops to answer, and only then it stops the work:
// an engine that hears nothing sends the work again, and one that hears of a failure does not.
func runMediaWorker(ctx context.Context, cfg *config.Config) error {
	jobs, stopJobs := context.WithCancel(context.WithoutCancel(ctx))
	defer stopJobs()
	handler, err := di.NewMediaWorker(jobs, cfg)
	if err != nil {
		return err
	}
	media.HideFromPrograms()
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	listener, err := new(net.ListenConfig).Listen(ctx, "tcp", net.JoinHostPort(cfg.Server.Host, cfg.Server.Port))
	if err != nil {
		return err
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(listener) }()
	log.Info().Str("addr", listener.Addr().String()).Msg("media worker listening")
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.Params.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(closing); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}
