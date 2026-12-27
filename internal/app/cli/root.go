// Package cli provides the root command for the FUSE Workflow Engine CLI
package cli

import (
	"os"
	"strings"

	"github.com/fatih/color"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

// version is set at build time by scripts/build-release.sh and the Dockerfile.
var version = "dev"

var loglevel string
var logformat string
var observer bool
var port string
var nocolor bool

// Run runs the CLI
func Run() {
	if err := newRoot().Execute(); err != nil {
		say(os.Stderr, "%s %s", red("Error:"), explain(err))
		os.Exit(exitCode(err))
	}
}

func newRoot() *cobra.Command {
	rootCmd := &cobra.Command{
		Use:           "fuse",
		Short:         "Fuse, the workflow engine: run it, and work with the engines you have",
		Version:       version,
		SilenceErrors: true, // Run prints it
		SilenceUsage:  true,
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			setupGlobalConfig(cmd)
		},
		Run: func(cmd *cobra.Command, _ []string) {
			err := cmd.Help()
			if err != nil {
				log.Error().Msgf("Failed to print help: %v", err)
				os.Exit(1)
			}
		},
	}

	setupRootFlags(rootCmd)

	rootCmd.AddCommand(newDevCommand())
	rootCmd.AddCommand(newServersCommand())
	rootCmd.AddCommand(newDoctorCommand())
	rootCmd.AddCommand(newRunCommand())
	rootCmd.AddCommand(newRunsCommand())
	rootCmd.AddCommand(newUICommand())
	rootCmd.AddCommand(newMCPCommand())
	rootCmd.AddCommand(newServerCommand())
	rootCmd.AddCommand(newMediaWorkerCommand())
	rootCmd.AddCommand(newMigrateCommand())
	rootCmd.AddCommand(newSeedCommand())
	rootCmd.AddCommand(newSecretsCommand())
	rootCmd.AddCommand(newCredentialsCommand())
	rootCmd.AddCommand(newAPIKeysCommand())
	rootCmd.AddCommand(newWorkflowCommand())
	rootCmd.AddCommand(newDiffCommand())
	rootCmd.AddCommand(newApplyCommand())
	rootCmd.AddCommand(newMermaidCommand())
	rootCmd.AddCommand(newHealthCommand())
	markUsageErrors(rootCmd)

	return rootCmd
}

func setupGlobalConfig(cmd *cobra.Command) {
	cfg := config.Instance()

	// Like --port, --loglevel overrides the environment only when it is given.
	if cmd.Flags().Changed("loglevel") || cfg.Params.LogLevel == "" {
		cfg.Params.LogLevel = loglevel
	}
	level, err := zerolog.ParseLevel(strings.ToLower(cfg.Params.LogLevel))
	if err != nil {
		level = zerolog.InfoLevel // Default fallback
	}
	zerolog.SetGlobalLevel(level)
	if logformat != "" {
		cfg.Params.LogFormat = logformat
	}
	cfg.Params.ActorObserver = observer
	// Only an explicit --port overrides PORT; otherwise the flag default would always
	// win over the environment, which platforms like Laravel Cloud use to assign the port.
	if cmd.Flags().Changed("port") {
		cfg.Server.Port = port
	}
	color.NoColor = color.NoColor || nocolor
}

// Initialize the root command
func setupRootFlags(rootCmd *cobra.Command) {
	rootCmd.PersistentFlags().StringVarP(
		&loglevel,
		"loglevel",
		"l",
		"info",
		"Log level (debug, info, warn, error)",
	)
	rootCmd.PersistentFlags().BoolVarP(
		&observer,
		"observer",
		"o",
		false,
		"Run the actor observer app",
	)
	rootCmd.PersistentFlags().StringVarP(
		&port,
		"port",
		"p",
		"9090",
		"Port to listen on for HTTP requests",
	)
	rootCmd.PersistentFlags().StringVar(
		&logformat,
		"log-format",
		"",
		"Log output format: json (default) or console",
	)
	rootCmd.PersistentFlags().BoolVar(
		&nocolor,
		"no-color",
		false,
		"Disable color output",
	)
}
