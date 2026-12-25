package cli

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/app/di"
	"github.com/open-source-cloud/fuse/internal/logging"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/spf13/cobra"
	"go.uber.org/fx"
)

const (
	devHost   = "127.0.0.1"
	devMemory = "memory"
)

func newDevCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "dev [folder]",
		Short: "Start an engine on this computer to try things, in memory",
		Long: "Starts an engine that keeps everything in memory and answers only on this computer, without an API key. Whatever " +
			"DB_*, OBJECT_STORE_*, HA_* and CLUSTER_* variables say, it touches no database and no bucket. With a folder, it saves " +
			"the .json workflow files in it first. The other commands reach it as the server \"local\". Stop it with Ctrl+C, " +
			"and what it had is gone.",
		Example: "  fuse dev\n  fuse dev ./workflows",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var files []workflowFile
			if len(args) == 1 {
				var err error
				if files, err = readWorkflowFolder(args[0]); err != nil {
					return err
				}
			}
			quietLog(cmd)
			cfg := config.Instance()
			useMemoryOnly(cfg)
			if err := portIsFree(cmd.Context(), cfg.Server.Port); err != nil {
				return err
			}
			return runDev(cmd, cfg, files)
		},
	}
}

// useMemoryOnly makes the engine a private one, whatever the environment of the shell says.
func useMemoryOnly(cfg *config.Config) {
	cfg.Environment = "default"
	cfg.Server.Host = devHost
	cfg.Database.Driver = devMemory
	cfg.ObjectStore.Driver = devMemory
	cfg.Secrets.Driver = devMemory
	cfg.HA.Enabled = false
	cfg.Cluster.Enabled = false
	cfg.APIAuth.Enabled = false
	cfg.Email.SMTPAddr = ""
	if logformat == "" && os.Getenv("LOG_FORMAT") == "" && isTerminal(os.Stdout) {
		cfg.Params.LogFormat = logging.LogFormatConsole
	}
}

// portIsFree tells about a busy port in plain words, before the engine starts and fails on it.
func portIsFree(ctx context.Context, port string) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(devHost, port))
	if err != nil {
		return fmt.Errorf("port %s is in use, maybe by another engine. Pick another one, for example: fuse dev -p 9191", port)
	}
	return listener.Close()
}

func runDev(cmd *cobra.Command, cfg *config.Config, files []workflowFile) error {
	started := make(chan error, 1)
	app := fx.New(
		di.AllModules,
		fx.Invoke(func(graphs services.GraphService, lc fx.Lifecycle, sd fx.Shutdowner) {
			lc.Append(fx.Hook{OnStart: func(context.Context) error {
				// The server starts in its own OnStart hook, so wait for it outside of this one.
				go func() {
					err := welcomeDev(cmd.OutOrStdout(), cfg, graphs, files)
					if err != nil {
						started <- err
						_ = sd.Shutdown()
					}
				}()
				return nil
			}})
		}),
		fx.WithLogger(logging.NewFxLogger()),
	)
	app.Run()
	if err := app.Err(); err != nil {
		return err
	}
	select {
	case err := <-started:
		return err
	default:
		return nil
	}
}

// welcomeDev waits for the engine, saves the files and says how to use it.
func welcomeDev(out io.Writer, cfg *config.Config, graphs services.GraphService, files []workflowFile) error {
	address := "http://localhost:" + cfg.Server.Port
	if err := workflowWaitHealth(&http.Client{Timeout: time.Second}, address); err != nil {
		return err
	}
	for _, file := range files {
		schema, err := workflow.NewGraphSchemaFromJSON(file.raw)
		if err == nil {
			_, err = graphs.Upsert(schema.ID, schema)
		}
		if err != nil {
			return fmt.Errorf("save %s: %w. Check it with: fuse workflow validate %s", file.path, err, file.path)
		}
		say(out, "saved %s", file.id)
	}
	say(out, "%s on %s, in memory", bold("Fuse is running"), address)
	say(out, "  API docs  %s/docs", address)
	if cfg.MCP.Enabled {
		say(out, "  MCP       %s/mcp", address)
	}
	if address != localURL {
		say(out, "  Reach it  fuse servers add dev %s", address)
	}
	say(out, "Stop it with Ctrl+C. Everything in it is then gone.")
	return nil
}
