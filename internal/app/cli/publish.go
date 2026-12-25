package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aymanbagabas/go-udiff"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/spf13/cobra"
)

// jsonExt is the extension of the workflow files.
const jsonExt = ".json"

// telegramWebhookFailed is the action of a save that could not point a Telegram bot at the engine.
const telegramWebhookFailed = "failed"

// workflowFile is one workflow of the folder, compared with the engine.
type workflowFile struct {
	path string
	id   string
	raw  []byte
	// saved reports whether the engine has the workflow.
	saved bool
	// diff is what a save would change in the saved workflow, empty when nothing.
	diff string
}

func (f workflowFile) toPublish() bool { return !f.saved || f.diff != "" }

// publisher compares a folder of workflow files with a running engine.
type publisher struct {
	client *fuse.Client
	out    io.Writer
	strict bool
}

type publishFlags struct {
	server string
	strict bool
}

func newDiffCommand() *cobra.Command {
	var flags publishFlags
	cmd := &cobra.Command{
		Use:   "diff <folder>",
		Short: "Show what fuse apply would change on a running engine",
		Long: "Checks every .json workflow file of a folder and its subfolders with a running engine, and shows what differs " +
			"from the active versions there. It changes nothing. Exits non-zero when a file has an error, or with --strict a " +
			"warning, and not because of differences. The API key comes from " + apiKeyEnv + " and needs the read scope.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := newPublisher(cmd, flags)
			if err != nil {
				return err
			}
			_, err = p.compare(cmd, args[0])
			return err
		},
	}
	flags.register(cmd)
	return cmd
}

func newApplyCommand() *cobra.Command {
	var flags publishFlags
	var comment string
	cmd := &cobra.Command{
		Use:   "apply <folder>",
		Short: "Publish the workflow files of a folder that differ from a running engine",
		Long: "Does what fuse diff does, then saves the new and changed workflows as their next active version. When a file " +
			"has an error, or with --strict a warning, it publishes nothing. Workflows of the engine that have no file are " +
			"left as they are. The API key comes from " + apiKeyEnv + " and needs the write scope.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := newPublisher(cmd, flags)
			if err != nil {
				return err
			}
			files, err := p.compare(cmd, args[0])
			if err != nil {
				return err
			}
			return p.publish(cmd.Context(), files, comment)
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVar(&comment, "comment", "", "Comment of the new versions, for example the commit")
	return cmd
}

func (f *publishFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.server, "server", "", "Address of the running engine, for example https://fuse.example.com")
	cmd.Flags().BoolVar(&f.strict, "strict", false, "Fail on warnings too")
	_ = cmd.MarkFlagRequired("server")
}

func newPublisher(cmd *cobra.Command, flags publishFlags) (*publisher, error) {
	cmd.SilenceUsage = true
	quietLog(cmd)
	client, err := newEngineClient(flags.server, os.Getenv(apiKeyEnv))
	if err != nil {
		return nil, err
	}
	return &publisher{client: client, out: cmd.OutOrStdout(), strict: flags.strict}, nil
}

// compare checks the files, compares them with the engine and prints the differences.
func (p *publisher) compare(cmd *cobra.Command, folder string) ([]workflowFile, error) {
	files, err := readWorkflowFolder(folder)
	if err != nil {
		return nil, err
	}
	if err := p.validate(cmd, files); err != nil {
		return nil, err
	}
	list, err := p.client.ListSchemas(cmd.Context())
	if err != nil {
		return nil, err
	}
	saved := make(map[string]bool, len(list.Items))
	for _, item := range list.Items {
		saved[item.SchemaID] = true
	}
	for i := range files {
		if !saved[files[i].id] {
			continue
		}
		files[i].saved = true
		delete(saved, files[i].id)
		if files[i].diff, err = p.diff(cmd.Context(), files[i]); err != nil {
			return nil, fmt.Errorf("compare %s: %w", files[i].path, err)
		}
	}
	p.printPlan(files, saved)
	return files, nil
}

// readWorkflowFolder reads the .json files of a folder and its subfolders, except hidden ones.
func readWorkflowFolder(folder string) ([]workflowFile, error) {
	var files []workflowFile
	pathOf := map[string]string{}
	err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != folder && strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != jsonExt {
			return nil
		}
		raw, err := os.ReadFile(path) //nolint:gosec // CLI reads user-provided paths
		if err != nil {
			return err
		}
		file := workflowFile{path: path, id: schemaIDOf(raw), raw: raw}
		if other, taken := pathOf[file.id]; taken && file.id != "" {
			return fmt.Errorf("%s and %s both have the workflow id %q", other, path, file.id)
		}
		pathOf[file.id] = path
		files = append(files, file)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read workflow folder: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no .json files in %s", folder)
	}
	return files, nil
}

// schemaIDOf returns the id of a workflow file, or an empty string when it has none. The check of
// the file says what is wrong with it.
func schemaIDOf(raw []byte) string {
	var schema struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &schema)
	return schema.ID
}

// validate checks every file with the engine and prints the problems.
func (p *publisher) validate(cmd *cobra.Command, files []workflowFile) error {
	ids := make(map[string]bool, len(files))
	for _, file := range files {
		ids[file.id] = true
	}
	local := builtInValidator(func(schemaID string) (bool, error) { return ids[schemaID], nil })
	engine := engineValidator(p.client, local)

	failed := 0
	for _, file := range files {
		problems, err := engine(cmd, file.raw)
		if err != nil {
			return fmt.Errorf("validate %s: %w", file.path, err)
		}
		localProblems, err := local(cmd, file.raw)
		if err != nil {
			return fmt.Errorf("validate %s: %w", file.path, err)
		}
		if field := newerField(localProblems, problems); field != "" {
			return fmt.Errorf("%s: this fuse does not know the field %s, but the engine does: use the version of the engine", file.path, field)
		}
		problems = withoutFolderWorkflows(problems, localProblems)
		if len(problems) > 0 {
			printProblems(p.out, file.path, problems)
		}
		if workflow.HasSchemaErrors(problems) || (p.strict && len(problems) > 0) {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d workflow files failed", failed, len(files))
	}
	return nil
}

// newerField returns a field that only the engine knows. This program would leave it out of the
// comparison, and call a changed file unchanged.
func newerField(local, engine []workflow.SchemaProblem) string {
	for _, p := range local {
		if p.Code == workflow.ProblemUnknownField && !hasProblem(engine, p.Code, p.Path) {
			return p.Path
		}
	}
	return ""
}

// withoutFolderWorkflows leaves out the warnings about sub-workflows that are not saved yet but
// are in the folder: local knows those.
func withoutFolderWorkflows(engine, local []workflow.SchemaProblem) []workflow.SchemaProblem {
	return slices.DeleteFunc(engine, func(p workflow.SchemaProblem) bool {
		return p.Code == workflow.ProblemUnknownSchema && !hasProblem(local, p.Code, p.Path)
	})
}

func hasProblem(problems []workflow.SchemaProblem, code, path string) bool {
	return slices.ContainsFunc(problems, func(p workflow.SchemaProblem) bool { return p.Code == code && p.Path == path })
}

// diff compares a file with the active version of its workflow.
func (p *publisher) diff(ctx context.Context, file workflowFile) (string, error) {
	active, err := p.client.GetSchemaJSON(ctx, file.id)
	if err != nil {
		return "", err
	}
	before, err := indentJSON(active)
	if err != nil {
		return "", err
	}
	after, err := savedForm(file.raw)
	if err != nil {
		return "", err
	}
	return udiff.Unified("engine/"+file.id, file.path, before, after), nil
}

// savedForm returns a workflow file as the engine would give it back after a save, so that the
// order of the fields, spaces and empty values are not differences.
func savedForm(raw []byte) (string, error) {
	schema, err := workflow.NewGraphSchemaFromJSON(raw)
	if err != nil {
		return "", err
	}
	saved, err := json.Marshal(schema.Clone())
	if err != nil {
		return "", err
	}
	return indentJSON(saved)
}

// indentJSON writes JSON with sorted keys, one value per line.
func indentJSON(raw []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", err
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return out.String(), nil
}

// printPlan prints what differs. onlyOnEngine has the ids of the workflows without a file.
func (p *publisher) printPlan(files []workflowFile, onlyOnEngine map[string]bool) {
	added, changed := 0, 0
	for _, file := range files {
		switch {
		case !file.saved:
			added++
			_, _ = fmt.Fprintf(p.out, "new: %s (%s)\n", file.id, file.path)
		case file.diff != "":
			changed++
			_, _ = fmt.Fprintf(p.out, "changed: %s (%s)\n%s\n", file.id, file.path, file.diff)
		}
	}
	if len(onlyOnEngine) > 0 {
		ids := make([]string, 0, len(onlyOnEngine))
		for id := range onlyOnEngine {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		_, _ = fmt.Fprintf(p.out, "only on the engine, left as they are: %s\n", strings.Join(ids, ", "))
	}
	_, _ = fmt.Fprintf(p.out, "%d new, %d changed, %d unchanged\n", added, changed, len(files)-added-changed)
}

// publish saves the files that differ. It stops at the first save that fails; the next apply goes
// on from there, because what was published is then unchanged.
func (p *publisher) publish(ctx context.Context, files []workflowFile, comment string) error {
	var botErrors []error
	for _, file := range files {
		if !file.toPublish() {
			continue
		}
		res, err := p.client.UpsertSchemaJSONWithComment(ctx, file.id, file.raw, comment)
		if err != nil {
			return fmt.Errorf("publish %s: %w", file.path, err)
		}
		_, _ = fmt.Fprintf(p.out, "published: %s\n", file.id)
		if bot := res.TelegramWebhook; bot != nil && bot.Action == telegramWebhookFailed {
			botErrors = append(botErrors, fmt.Errorf("%s was published, but its Telegram bot was not updated: %s", file.id, bot.Error))
		}
	}
	return errors.Join(botErrors...)
}
