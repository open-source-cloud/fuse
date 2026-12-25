package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
)

// apiKeyEnv holds the key --server sends. It is not a flag, so it stays out of the shell history.
const apiKeyEnv = "FUSE_API_KEY" //nolint:gosec // G101 false positive: name of a variable, not a secret

// schemaValidator returns the problems of a workflow schema.
type schemaValidator func(cmd *cobra.Command, raw []byte) ([]workflow.SchemaProblem, error)

func newWorkflowValidateCommand() *cobra.Command {
	var server string
	var strict bool
	cmd := &cobra.Command{
		Use:   "validate <file.json>...",
		Short: "Check workflow files without saving or running them",
		Long: "Checks workflow graph JSON files and prints every problem with its place in the file. An error makes a save fail. " +
			"A warning can be saved, but the workflow will not run as written. Exits non-zero when a file has an error, or " +
			"with --strict a warning. By default it runs offline and knows only the built-in packages. With --server it asks a " +
			"running engine, which also knows its other packages and saved workflows; the API key comes from " + apiKeyEnv + ".",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, files []string) error {
			cmd.SilenceUsage = true
			quietLog(cmd)
			validate := offlineValidator()
			if server != "" {
				var err error
				if validate, err = serverValidator(server, os.Getenv(apiKeyEnv), validate); err != nil {
					return err
				}
			}
			return validateWorkflowFiles(cmd, files, validate, strict)
		},
	}
	cmd.Flags().StringVar(&server, "server", "", "Address of a running engine to check with, for example http://localhost:9090")
	cmd.Flags().BoolVar(&strict, "strict", false, "Fail on warnings too")
	return cmd
}

// quietLog leaves out what is not a warning, unless --loglevel is given: the report is the output.
func quietLog(cmd *cobra.Command) {
	if !cmd.Flags().Changed("loglevel") {
		zerolog.SetGlobalLevel(zerolog.WarnLevel)
	}
}

func validateWorkflowFiles(cmd *cobra.Command, files []string, validate schemaValidator, strict bool) error {
	failed := 0
	for _, file := range files {
		raw, err := os.ReadFile(file) //nolint:gosec // CLI reads user-provided paths
		if err != nil {
			return fmt.Errorf("read workflow file: %w", err)
		}
		problems, err := validate(cmd, raw)
		if err != nil {
			return fmt.Errorf("validate %s: %w", file, err)
		}
		printProblems(cmd.OutOrStdout(), file, problems)
		if workflow.HasSchemaErrors(problems) || (strict && len(problems) > 0) {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d workflow files failed", failed, len(files))
	}
	return nil
}

func printProblems(w io.Writer, file string, problems []workflow.SchemaProblem) {
	if len(problems) == 0 {
		_, _ = fmt.Fprintf(w, "%s: ok\n", file)
		return
	}
	_, _ = fmt.Fprintf(w, "%s:\n", file)
	for _, p := range problems {
		place := p.Path
		if owner := p.Node + p.Edge; owner != "" { // a problem has one or the other
			place += " (" + owner + ")"
		}
		if place != "" {
			place += ": "
		}
		_, _ = fmt.Fprintf(w, "  %s: %s%s [%s]\n", p.Severity, place, p.Message, p.Code)
	}
}

// offlineValidator checks with the built-in packages. It cannot tell which workflows are saved.
func offlineValidator() schemaValidator {
	return builtInValidator(nil)
}

// builtInValidator checks with the built-in packages, and with schemaExists when it is not nil.
func builtInValidator(schemaExists func(schemaID string) (bool, error)) schemaValidator {
	registry := packages.NewPackageRegistry()
	for _, pkg := range packages.NewInternal(llm.NewRegistry(nil, ""), registry, nil).List() {
		registry.Register(pkg)
	}
	lookups := workflow.SchemaLookups{Function: services.FunctionLookup(registry), SchemaExists: schemaExists}
	return func(_ *cobra.Command, raw []byte) ([]workflow.SchemaProblem, error) {
		return workflow.CheckSchema("", raw, lookups)
	}
}

// serverValidator checks with a running engine. A file without a readable id has no address there,
// so it goes to offline, which reports that.
func serverValidator(server, apiKey string, offline schemaValidator) (schemaValidator, error) {
	client, err := newEngineClient(server, apiKey)
	if err != nil {
		return nil, err
	}
	return engineValidator(client, offline), nil
}

func newEngineClient(server, apiKey string) (*fuse.Client, error) {
	var options []fuse.Option
	if apiKey != "" {
		options = append(options, fuse.WithAPIKey(apiKey))
	}
	return fuse.NewClient(server, options...)
}

func engineValidator(client *fuse.Client, offline schemaValidator) schemaValidator {
	return func(cmd *cobra.Command, raw []byte) ([]workflow.SchemaProblem, error) {
		var schema struct {
			ID string `json:"id"`
		}
		var wrongType *json.UnmarshalTypeError
		if err := json.Unmarshal(raw, &schema); (err != nil && !errors.As(err, &wrongType)) || schema.ID == "" {
			return offline(cmd, raw)
		}
		res, err := client.ValidateSchemaJSON(cmd.Context(), schema.ID, raw)
		if err != nil {
			return nil, err
		}
		problems := make([]workflow.SchemaProblem, len(res.Problems))
		for i, p := range res.Problems {
			problems[i] = workflow.SchemaProblem{
				Severity: workflow.ProblemSeverity(p.Severity), Code: p.Code, Path: p.Path, Node: p.Node, Edge: p.Edge, Message: p.Message,
			}
		}
		return problems, nil
	}
}
