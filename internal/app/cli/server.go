package cli

import (
	"errors"

	"github.com/open-source-cloud/fuse/internal/app/di"
	"github.com/spf13/cobra"
	"go.uber.org/fx"
)

func newServerCommand() *cobra.Command {
	serverCmd := &cobra.Command{
		Use:   "server",
		Short: "Start the FUSE Workflow Engine application server",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return errors.New("fuse server starts an engine and takes no arguments. To save the address of one, use fuse servers")
			}
			return nil
		},
		Run: func(_ *cobra.Command, _ []string) {
			di.Run(fx.Options(
				di.AllModules,
			))
		},
	}
	return serverCmd
}
