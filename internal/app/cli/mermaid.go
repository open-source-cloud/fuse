package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/spf13/cobra"
)

func newMermaidCommand() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "mermaid",
		Short: "Print a workflow file as a Mermaid flowchart",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				return errors.New("a workflow file is required (-c <file.json>)")
			}
			cmd.SilenceUsage = true
			spec, err := os.ReadFile(file) //nolint:gosec // CLI reads a user-provided path
			if err != nil {
				return fmt.Errorf("read workflow file: %w", err)
			}
			schema, err := workflow.NewGraphSchemaFromJSON(spec)
			if err != nil {
				return fmt.Errorf("parse workflow file: %w", err)
			}
			graph, err := workflow.NewGraph(schema)
			if err != nil {
				return fmt.Errorf("read the graph of %s: %w", file, err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), graph.MermaidFlowchart())
			return err
		},
	}
	cmd.Flags().StringVarP(&file, "config", "c", "", "Path to the workflow JSON file")
	return cmd
}
