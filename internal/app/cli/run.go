package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/spf13/cobra"
)

const (
	followFast = 300 * time.Millisecond
	followSlow = 2 * time.Second
	// followSlowAfter is how long a run is asked about often. Most end before it.
	followSlowAfter = 10 * time.Second
	// notSavedYet is how long a run that was just started may be unknown to the engine.
	notSavedYet = 15 * time.Second
	// followRetries is how many calls in a row may fail before a follow gives up.
	followRetries = 5
	// maxInputBytes limits an input read from a file.
	maxInputBytes = 32 << 20
)

type runFlags struct {
	server      string
	input       string
	environment string
	key         string
	detach      bool
	asJSON      bool
}

func newRunCommand() *cobra.Command {
	var flags runFlags
	cmd := &cobra.Command{
		Use:   "run <workflow>",
		Short: "Run a saved workflow and follow it until it ends",
		Long: "Starts a workflow that is saved on the engine, prints each step as it ends, and then the result. It exits with " +
			"4 when the run fails or is cancelled. Ctrl+C stops following, and the run goes on.",
		Example: "  fuse run daily-report\n" +
			"  fuse run send-invoice --input '{\"order\": 42}'\n" +
			"  fuse run send-invoice --input @order.json --json",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeWorkflows,
		RunE:              func(cmd *cobra.Command, args []string) error { return runSaved(cmd, args[0], flags) },
	}
	addServerFlag(cmd, &flags.server)
	addJSONFlag(cmd, &flags.asJSON)
	cmd.Flags().StringVarP(&flags.input, "input", "i", "", "The input: a JSON object, @file.json, or - for the standard input")
	cmd.Flags().StringVarP(&flags.environment, "environment", "e", "", "The environment of its secrets. The engine has a default")
	cmd.Flags().StringVar(&flags.key, "idempotency-key", "", "Running again with the same key gives the first run back")
	cmd.Flags().BoolVarP(&flags.detach, "detach", "d", false, "Start it and do not wait")
	return cmd
}

func runSaved(cmd *cobra.Command, schemaID string, flags runFlags) error {
	input, err := readInput(cmd.InOrStdin(), flags.input)
	if err != nil {
		return usageError(err)
	}
	t, client, err := connect(cmd, flags.server)
	if err != nil {
		return err
	}
	showTarget(cmd, t)
	run, err := client.TriggerWorkflow(cmd.Context(), fuse.TriggerWorkflowRequest{
		SchemaID: schemaID, Input: input, Environment: flags.environment, IdempotencyKey: flags.key,
	})
	if err != nil {
		return withFieldProblems(err)
	}
	rememberRun(cmd, t, run.WorkflowID)
	if flags.detach {
		if flags.asJSON {
			return printJSON(cmd.OutOrStdout(), run)
		}
		say(cmd.OutOrStdout(), "started %s\nFollow it with: fuse runs follow", run.WorkflowID)
		return nil
	}
	return followRun(cmd, client, run.WorkflowID, flags.asJSON)
}

// readInput reads the input of a run: JSON, @file or - for the standard input.
func readInput(stdin io.Reader, value string) (map[string]any, error) {
	if value == "" {
		return nil, nil
	}
	raw := []byte(value)
	var err error
	if value == "-" {
		raw, err = io.ReadAll(io.LimitReader(stdin, maxInputBytes))
	} else if path, isFile := strings.CutPrefix(value, "@"); isFile {
		raw, err = os.ReadFile(path) //nolint:gosec // CLI reads a user-provided path
	}
	if err != nil {
		return nil, fmt.Errorf("read the input: %w", err)
	}
	var input map[string]any
	err = json.Unmarshal(raw, &input)
	var wrongType *json.UnmarshalTypeError
	if errors.As(err, &wrongType) || (err == nil && input == nil) {
		return nil, errors.New("the input must be a JSON object, such as '{\"order\": 42}'")
	}
	if err != nil {
		return nil, fmt.Errorf("the input is not valid JSON: %w", err)
	}
	return input, nil
}

// withFieldProblems adds what is wrong with each field of an input that the workflow does not accept.
func withFieldProblems(err error) error {
	var apiErr *fuse.APIError
	if !errors.As(err, &apiErr) || len(apiErr.Problems) == 0 {
		return err
	}
	var details strings.Builder
	for _, p := range apiErr.Problems {
		_, _ = fmt.Fprintf(&details, "\n  %s: %s", p.Field, p.Message)
	}
	return fmt.Errorf("%w%s", err, details.String())
}

// rememberRun makes a run the default of fuse runs show and the others.
func rememberRun(cmd *cobra.Command, t target, workflowID string) {
	if err := saveLastRun(t, workflowID); err != nil { // the run started, which is what matters
		say(cmd.ErrOrStderr(), "%s this run is not remembered: %v", yellow("Warning:"), err)
	}
}

func saveLastRun(t target, workflowID string) error {
	store, err := cliconfig.DefaultStore()
	if err != nil {
		return err
	}
	return store.SetLastRun(t.URL, workflowID)
}

// followRun prints the steps of a run on stderr as they end, and its result on stdout.
func followRun(cmd *cobra.Command, client fuse.API, workflowID string, asJSON bool) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	progress := cmd.ErrOrStderr()
	say(progress, "run %s", workflowID)

	steps := newStepPrinter(progress)
	trace, err := watchTrace(ctx, client, workflowID, steps.print)
	if ctx.Err() != nil {
		return &exitError{code: exitInterrupted, err: fmt.Errorf("stopped following. The run goes on: fuse runs follow %s", workflowID)}
	}
	if err != nil {
		return err
	}
	if asJSON {
		result, err := client.GetWorkflowResult(ctx, workflowID, 0)
		if err != nil {
			return err
		}
		if err := printJSON(cmd.OutOrStdout(), result); err != nil {
			return err
		}
		return runError(trace)
	}
	say(progress, "%s in %s", stateColor(trace.Status), shortDuration(trace.Duration))
	if trace.Status == fuse.StateFinished {
		result, err := client.GetWorkflowResult(ctx, workflowID, 0)
		if err != nil {
			return err
		}
		if result.Output != nil {
			return printJSON(cmd.OutOrStdout(), result.Output)
		}
	}
	return runError(trace)
}

// runError is the error of a run that did not finish.
func runError(trace *fuse.ExecutionTrace) error {
	if trace.Status == fuse.StateFinished {
		return nil
	}
	reason := ""
	if trace.Error != nil {
		reason = ": " + clean(*trace.Error)
	}
	return &exitError{code: exitRunFailed, err: fmt.Errorf("the run ended as %s%s\nSee every step with: fuse runs show %s", trace.Status, reason, trace.WorkflowID)}
}

// watchTrace reads the trace of a run until it ends, and gives every one it reads to each.
func watchTrace(ctx context.Context, client fuse.API, workflowID string, each func(*fuse.ExecutionTrace)) (*fuse.ExecutionTrace, error) {
	start := time.Now()
	failures, seen := 0, false
	for {
		trace, err := client.GetWorkflowTrace(ctx, workflowID)
		switch {
		case err == nil:
			failures, seen = 0, true
			each(trace)
			if fuse.IsTerminalState(trace.Status) {
				return trace, nil
			}
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case fuse.IsNotFound(err) && !seen && time.Since(start) < notSavedYet:
			// The engine answers a trigger before it saves the run.
		case fuse.IsNotFound(err) && stillRuns(ctx, client, workflowID):
			// An engine before v0.37 has no trace until the end.
		default:
			failures++
			if status := fuse.StatusCode(err); failures >= followRetries || (status >= 400 && status < 500) {
				return nil, err
			}
		}
		pause := followFast
		if time.Since(start) > followSlowAfter {
			pause = followSlow
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pause):
		}
	}
}

func stillRuns(ctx context.Context, client fuse.API, workflowID string) bool {
	run, err := client.GetWorkflow(ctx, workflowID)
	return err == nil && !fuse.IsTerminalState(run.Status)
}

// stepPrinter prints each step once when it ends, once when it takes long enough to wonder, and once
// when it was undone.
type stepPrinter struct {
	out     io.Writer
	ended   map[string]bool
	waiting map[string]bool
}

// stepIsLong is when a step that still runs is worth a line.
const stepIsLong = 2 * time.Second

func newStepPrinter(out io.Writer) *stepPrinter {
	return &stepPrinter{out: out, ended: map[string]bool{}, waiting: map[string]bool{}}
}

func (p *stepPrinter) print(trace *fuse.ExecutionTrace) {
	for _, step := range trace.Steps {
		// A retry is a new attempt of the same step.
		id := fmt.Sprintf("%s/%d", step.ExecID, step.Attempt)
		switch {
		case step.CompletedAt != nil && step.Status != stepRunning && !p.ended[id]:
			p.ended[id] = true
			say(p.out, "%s", stepLine(step))
		case step.Status == stepRunning && !p.waiting[id] && time.Since(step.StartedAt) > stepIsLong:
			p.waiting[id] = true
			say(p.out, "%s", stepLine(step))
		}
		if undo := id + "/undo"; step.Undo != nil && step.Undo.Status != stepRunning && !p.ended[undo] {
			p.ended[undo] = true
			say(p.out, "%s", undoLine(step))
		}
	}
}
