package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/spf13/cobra"
)

// Statuses of a step in a trace.
const (
	stepRunning   = "running"
	stepCompleted = "completed"
	stepFailed    = "failed"
)

// States of a saved workflow.
const (
	stateOn  = "on"
	stateOff = "off"
)

const (
	defaultRunsShown = 20
	maxRunsShown     = 100
	completeTimeout  = 3 * time.Second
)

var runStates = []string{
	fuse.StateUntriggered, fuse.StateRunning, fuse.StateSleeping, fuse.StateFinished, fuse.StateError, fuse.StateCancelled,
}

func newRunsCommand() *cobra.Command {
	var server, workflowID, status string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "List the runs of an engine, and show, follow, cancel or repeat one",
		Long: "Without a subcommand it lists the latest runs. The subcommands take the id of a run. Without one they use the last " +
			"run you started from this computer on that engine.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 || limit > maxRunsShown {
				return usageError(fmt.Errorf("--limit goes from 1 to %d", maxRunsShown))
			}
			t, client, err := connect(cmd, server)
			if err != nil {
				return err
			}
			showTarget(cmd, t)
			list, err := client.ListWorkflows(cmd.Context(), fuse.ListWorkflowsOptions{
				SchemaID: workflowID, ListExecutionsOptions: fuse.ListExecutionsOptions{Status: status, Size: limit},
			})
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), list)
			}
			return printRuns(cmd.OutOrStdout(), list)
		},
	}
	addServerFlag(cmd, &server)
	addJSONFlag(cmd, &asJSON)
	cmd.Flags().StringVarP(&workflowID, "workflow", "w", "", "Only the runs of this workflow")
	cmd.Flags().StringVar(&status, "status", "", "Only the runs in this state: "+strings.Join(runStates, ", "))
	cmd.Flags().IntVarP(&limit, "limit", "n", defaultRunsShown, "How many")
	_ = cmd.RegisterFlagCompletionFunc("workflow", completeWorkflows)
	_ = cmd.RegisterFlagCompletionFunc("status", cobra.FixedCompletions(runStates, cobra.ShellCompDirectiveNoFileComp))
	cmd.AddCommand(newRunsShowCommand(), newRunsFollowCommand(), newRunsCancelCommand(), newRunsRetryCommand(), newRunsReplayCommand())
	return cmd
}

func printRuns(w io.Writer, list *fuse.ExecutionList) error {
	if len(list.Items) == 0 {
		say(w, "No runs.")
		return nil
	}
	rows := [][]string{{"RUN", "WORKFLOW", "STATE", "STARTED", "TOOK"}}
	for _, run := range list.Items {
		rows = append(rows, []string{run.WorkflowID, run.SchemaID, run.State, ago(run.CreatedAt), runTook(run)})
	}
	if err := printTable(w, rows); err != nil {
		return err
	}
	if more := list.Total - len(list.Items); more > 0 {
		say(w, "%s", faint(fmt.Sprintf("and %d more", more)))
	}
	return nil
}

// runTook is how long an ended run took. The list has no end time, but nothing changes after the end.
func runTook(run fuse.ExecutionSummary) string {
	if !fuse.IsTerminalState(run.State) {
		return ""
	}
	return roundDuration(run.UpdatedAt.Sub(run.CreatedAt))
}

// newRunCommandWith builds a subcommand that works on one run.
func newRunCommandWith(use, short string, do func(cmd *cobra.Command, client *fuse.Client, t target, workflowID string) error) *cobra.Command {
	var server string
	cmd := &cobra.Command{
		Use:   use + " [run]",
		Short: short,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, client, err := connect(cmd, server)
			if err != nil {
				return err
			}
			showTarget(cmd, t)
			workflowID, err := runOrLast(t, args)
			if err != nil {
				return err
			}
			return do(cmd, client, t, workflowID)
		},
	}
	addServerFlag(cmd, &server)
	return cmd
}

func runOrLast(t target, args []string) (string, error) {
	if len(args) == 1 {
		return args[0], nil
	}
	store, err := cliconfig.DefaultStore()
	if err != nil {
		return "", err
	}
	cfg, err := store.Load()
	if err != nil {
		return "", err
	}
	if last := cfg.LastRuns[t.URL]; last != "" {
		return last, nil
	}
	return "", usageError(errors.New("give the id of a run: you started none here yet. fuse runs lists them"))
}

func newRunsShowCommand() *cobra.Command {
	var asJSON, full bool
	cmd := newRunCommandWith("show", "Show a run: each step, how long it took, and what went wrong",
		func(cmd *cobra.Command, client *fuse.Client, _ target, workflowID string) error {
			trace, err := client.GetWorkflowTrace(cmd.Context(), workflowID)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), trace)
			}
			return printTrace(cmd.OutOrStdout(), trace, full)
		})
	addJSONFlag(cmd, &asJSON)
	cmd.Flags().BoolVar(&full, "full", false, "Also show the input and the output of each step")
	return cmd
}

func printTrace(w io.Writer, trace *fuse.ExecutionTrace, full bool) error {
	say(w, "%s  %s", bold(clean(trace.SchemaID)), trace.WorkflowID)
	say(w, "%s, started %s, took %s", stateColor(trace.Status), ago(trace.TriggeredAt), shortDuration(trace.Duration))
	for _, step := range trace.Steps {
		say(w, "%s", stepLine(step))
		if step.Undo != nil {
			say(w, "%s", undoLine(step))
		}
		if !full {
			continue
		}
		if err := printStepData(w, "input", step.Input); err != nil {
			return err
		}
		if step.Output != nil {
			if err := printStepData(w, "output", step.Output.Data); err != nil {
				return err
			}
		}
	}
	return nil
}

func printStepData(w io.Writer, name string, data map[string]any) error {
	if len(data) == 0 {
		return nil
	}
	var text strings.Builder
	if err := printJSON(&text, data); err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(text.String()), "\n")
	for i := range lines {
		lines[i] = clean(lines[i]) // JSON does not escape all of them
	}
	say(w, "    %s %s", faint(name), strings.Join(lines, "\n    "))
	return nil
}

func newRunsFollowCommand() *cobra.Command {
	var asJSON bool
	cmd := newRunCommandWith("follow", "Print the steps of a run as they end, then its result",
		func(cmd *cobra.Command, client *fuse.Client, _ target, workflowID string) error {
			return followRun(cmd, client, workflowID, asJSON)
		})
	addJSONFlag(cmd, &asJSON)
	return cmd
}

func newRunsCancelCommand() *cobra.Command {
	var reason string
	cmd := newRunCommandWith("cancel", "Stop a run",
		func(cmd *cobra.Command, client *fuse.Client, _ target, workflowID string) error {
			if _, err := client.CancelWorkflow(cmd.Context(), workflowID, reason); err != nil {
				return err
			}
			say(cmd.OutOrStdout(), "cancelled %s", workflowID)
			return nil
		})
	cmd.Flags().StringVar(&reason, "reason", "", "Why, for whoever looks at the run later")
	return cmd
}

func newRunsRetryCommand() *cobra.Command {
	var fromStart bool
	cmd := newRunCommandWith("retry", "Go on with a failed run from the step that failed",
		func(cmd *cobra.Command, client *fuse.Client, t target, workflowID string) error {
			req := fuse.RetryWorkflowRequest{Strategy: fuse.RetryFromFailed}
			if fromStart {
				req.Strategy = fuse.RetryFromScratch
			}
			res, err := client.RetryWorkflow(cmd.Context(), workflowID, req)
			if err != nil {
				return err
			}
			run := cmp.Or(res.NewWorkflowID, workflowID)
			rememberRun(cmd, t, run)
			say(cmd.OutOrStdout(), "retrying %s\nSee it with: fuse runs show", run)
			return nil
		})
	cmd.Flags().BoolVar(&fromStart, "from-start", false, "Start again as a new run, with the same input")
	return cmd
}

func newRunsReplayCommand() *cobra.Command {
	var req fuse.ReplayWorkflowRequest
	var input string
	cmd := newRunCommandWith("replay", "Run an ended run again as a new one, from any step",
		func(cmd *cobra.Command, client *fuse.Client, t target, workflowID string) error {
			var err error
			if req.Input, err = readInput(cmd.InOrStdin(), input); err != nil {
				return usageError(err)
			}
			res, err := client.ReplayWorkflow(cmd.Context(), workflowID, req)
			if err != nil {
				return withFieldProblems(err)
			}
			out := cmd.OutOrStdout()
			if res.DryRun {
				say(out, "would run again: %s\nwould keep: %s", listOr(res.Run, "nothing"), listOr(res.Reused, "nothing"))
				return nil
			}
			rememberRun(cmd, t, res.WorkflowID)
			say(out, "started %s\nFollow it with: fuse runs follow", res.WorkflowID)
			return nil
		})
	cmd.Long = "Runs the steps again, with their effects: an e-mail is sent again. Look first with --dry-run."
	cmd.Flags().StringVar(&req.FromNode, "from", "", "The step to start from. The default is the beginning")
	cmd.Flags().BoolVar(&req.FromFailed, "from-failed", false, "Start from the steps that failed")
	cmd.Flags().StringSliceVar(&req.KeepResults, "keep", nil, "Steps that keep the result they had, with commas")
	cmd.Flags().StringVar(&req.Version, "version", "", "Version of the workflow: active, original or a number. The default is active")
	cmd.Flags().StringVarP(&input, "input", "i", "", "Fields to change in the input: a JSON object, @file.json, or -")
	cmd.Flags().BoolVar(&req.DryRun, "dry-run", false, "Say which steps would run, and start nothing")
	cmd.MarkFlagsMutuallyExclusive("from", "from-failed")
	cmd.MarkFlagsMutuallyExclusive("input", "from-failed")
	return cmd
}

func newWorkflowListCommand() *cobra.Command {
	var server string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the workflows saved on an engine",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t, client, err := connect(cmd, server)
			if err != nil {
				return err
			}
			showTarget(cmd, t)
			list, err := client.ListSchemas(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), list)
			}
			if len(list.Items) == 0 {
				say(cmd.OutOrStdout(), "No workflows. Publish a folder of them with: fuse apply <folder>")
				return nil
			}
			rows := [][]string{{"WORKFLOW", "STATE", "NAME"}}
			for _, item := range list.Items {
				rows = append(rows, []string{item.SchemaID, onOrOff(item), clean(item.Name)})
			}
			return printTable(cmd.OutOrStdout(), rows)
		},
	}
	addServerFlag(cmd, &server)
	addJSONFlag(cmd, &asJSON)
	return cmd
}

func onOrOff(w fuse.SchemaSummary) string {
	if w.DisabledAt != nil { // an engine before v0.36 sends no enabled
		return stateOff
	}
	return stateOn
}

// completeWorkflows completes workflow ids in the shell, from the engine.
func completeWorkflows(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	server, _ := cmd.Flags().GetString("server")
	t, err := resolveTarget(server)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	client, err := t.client()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), completeTimeout)
	defer cancel()
	list, err := client.ListSchemas(ctx)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ids := make([]string, len(list.Items))
	for i, item := range list.Items {
		ids[i] = item.SchemaID
	}
	return ids, cobra.ShellCompDirectiveNoFileComp
}

// stepLine is one step for people: how it is, its name, how long it took and its error.
func stepLine(step fuse.TraceStep) string {
	mark := yellow(fmt.Sprintf("%-7s", step.Status))
	switch step.Status {
	case stepCompleted:
		mark = green("ok     ")
	case stepFailed:
		mark = red("failed ")
	}
	line := fmt.Sprintf("  %s  %s", mark, clean(step.FunctionNodeID))
	if step.CompletedAt != nil {
		line += "  " + faint(shortDuration(step.Duration))
	}
	if step.Attempt > 1 {
		line += faint(fmt.Sprintf("  attempt %d", step.Attempt))
	}
	if step.Error != nil {
		line += "\n           " + red(clean(*step.Error))
	}
	return line
}

// undoneMark is the Status of a step that was undone.
const undoneMark = "undone"

// undoLine says how a step was undone, or that it was not.
func undoLine(step fuse.TraceStep) string {
	mark := yellow(fmt.Sprintf("%-7s", "undo"))
	text := step.Undo.Status
	switch step.Undo.Status {
	case undoneMark:
		mark, text = green("undone "), ""
	case stepFailed:
		mark, text = red("undo   "), stepFailed
	}
	line := fmt.Sprintf("  %s  %s", mark, clean(step.FunctionNodeID))
	if text != "" {
		line += "  " + clean(text)
	}
	if step.Undo.CompletedAt != nil {
		line += "  " + faint(shortDuration(step.Undo.Duration))
	}
	if step.Undo.Error != nil {
		line += "\n           " + red(clean(*step.Undo.Error))
	}
	return line
}

func stateColor(state string) string {
	switch state {
	case fuse.StateFinished, stateOn:
		return green(state)
	case fuse.StateError, fuse.StateCancelled:
		return red(state)
	default:
		return yellow(state)
	}
}

// clean removes the control characters of text that comes from a workflow, which could change the
// terminal or fake a line.
func clean(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}

func listOr(items []string, empty string) string {
	return cmp.Or(clean(strings.Join(items, ", ")), empty)
}

func shortDuration(duration *string) string {
	if duration == nil {
		return "-"
	}
	d, err := time.ParseDuration(*duration)
	if err != nil {
		return *duration
	}
	return roundDuration(d)
}

func roundDuration(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return "<1ms"
	case d < time.Second:
		return d.Round(time.Millisecond).String()
	case d < time.Minute:
		return d.Round(100 * time.Millisecond).String()
	default:
		return d.Round(time.Second).String()
	}
}

func ago(at time.Time) string {
	d := time.Since(at)
	switch {
	case at.IsZero():
		return "-"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return at.Local().Format("2006-01-02 15:04")
	}
}
