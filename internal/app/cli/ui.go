package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/spf13/cobra"
)

const (
	uiRefresh = 2 * time.Second
	uiTimeout = 15 * time.Second
)

func newUICommand() *cobra.Command {
	var server string
	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Look at runs and workflows on a screen in the terminal",
		Long: "Opens a screen that keeps itself up to date: the latest runs, the steps of each one, the saved workflows and " +
			"your servers. It can also run, cancel, retry and replay, and asks before each. It needs a terminal: scripts " +
			"use fuse runs and fuse run.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !isTerminal(os.Stdin) || !isTerminal(os.Stdout) {
				return usageError(errors.New("fuse ui needs a terminal. In a script, use: fuse runs --json"))
			}
			t, client, err := connect(cmd, server)
			if err != nil {
				return err
			}
			servers, err := allServers()
			if err != nil {
				return err
			}
			_, err = tea.NewProgram(newUI(cmd.Context(), t, client, servers), tea.WithContext(cmd.Context())).Run()
			return err
		},
	}
	addServerFlag(cmd, &server)
	return cmd
}

func allServers() ([]cliconfig.Server, error) {
	store, err := cliconfig.DefaultStore()
	if err != nil {
		return nil, err
	}
	cfg, err := store.Load()
	if err != nil {
		return nil, err
	}
	local, _ := cfg.Find(cliconfig.LocalName)
	return append(slices.Clone(cfg.Servers), local), nil
}

type uiScreen int

const (
	uiRuns uiScreen = iota
	uiWorkflows
	uiServers
	// uiRun shows the steps of one run. The others are the tabs.
	uiRun
)

const uiTabs = 3

// ui is the state of the screen. Only Update changes it, and every call to the engine is a tea.Cmd.
type ui struct {
	ctx     context.Context //nolint:containedctx // bubbletea gives Update no context
	target  target
	client  fuse.API
	servers []cliconfig.Server

	screen uiScreen
	cursor [uiTabs]int
	width  int
	height int

	runs       []fuse.ExecutionSummary
	totalRuns  int
	workflows  []fuse.SchemaSummary
	onlySchema string
	onlyFailed bool

	runID  string
	trace  *fuse.ExecutionTrace
	full   bool
	scroll int

	// view counts the changes of what is shown, so an answer to an earlier question is dropped.
	view    int
	loading bool
	loaded  bool
	problem string
	note    string

	question *uiQuestion
	starting string // the workflow whose input is being typed
	input    textinput.Model
}

// uiQuestion is an action that waits for a yes.
type uiQuestion struct {
	text string
	do   tea.Cmd
}

type (
	uiTick   struct{}
	uiLoaded struct {
		view  int
		err   error
		apply func(m *ui)
	}
	// uiDone is the end of an action. openRun is the run to show next, if any.
	uiDone struct {
		server  string
		err     error
		note    string
		openRun string
	}
)

func newUI(ctx context.Context, t target, client fuse.API, servers []cliconfig.Server) *ui {
	return &ui{ctx: ctx, target: t, client: client, servers: servers, width: 80, height: 24}
}

func (m *ui) Init() tea.Cmd { return tea.Batch(m.load(), tick()) }

func tick() tea.Cmd {
	return tea.Tick(uiRefresh, func(time.Time) tea.Msg { return uiTick{} })
}

// Update handles a key, an answer of the engine or the clock.
func (m *ui) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case uiTick:
		if m.loading {
			return m, tick()
		}
		return m, tea.Batch(m.load(), tick())
	case uiLoaded:
		m.receive(msg)
		return m, nil
	case uiDone:
		return m, m.finish(msg)
	case tea.KeyPressMsg:
		return m, m.press(msg)
	}
	if m.starting != "" { // the cursor blinks, or text is pasted
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *ui) receive(msg uiLoaded) {
	if msg.view != m.view {
		return
	}
	m.loading = false
	if msg.err != nil {
		m.problem = explain(msg.err)
		return
	}
	m.problem, m.loaded = "", true
	msg.apply(m)
}

func (m *ui) finish(msg uiDone) tea.Cmd {
	if msg.server != m.target.URL { // the person went to another server
		return nil
	}
	if msg.err != nil {
		m.note = red(clean(explain(msg.err)))
		return nil
	}
	m.note = green(msg.note)
	if msg.openRun != "" {
		return m.openRun(msg.openRun)
	}
	return m.show(m.screen)
}

// show goes to a screen and loads it.
func (m *ui) show(screen uiScreen) tea.Cmd {
	m.screen = screen
	m.view++
	m.loading, m.loaded, m.problem = false, false, ""
	return m.load()
}

func (m *ui) openRun(id string) tea.Cmd {
	m.runID, m.trace, m.scroll = id, nil, 0
	return m.show(uiRun)
}

// load asks the engine for what the screen shows.
func (m *ui) load() tea.Cmd {
	view, client := m.view, m.client
	var fetch func(ctx context.Context) (func(*ui), error)
	switch m.screen {
	case uiRuns:
		opts := fuse.ListWorkflowsOptions{SchemaID: m.onlySchema, ListExecutionsOptions: fuse.ListExecutionsOptions{Size: maxRunsShown}}
		if m.onlyFailed {
			opts.Status = fuse.StateError
		}
		fetch = func(ctx context.Context) (func(*ui), error) {
			list, err := client.ListWorkflows(ctx, opts)
			return func(m *ui) { m.setRuns(list) }, err
		}
	case uiWorkflows:
		fetch = func(ctx context.Context) (func(*ui), error) {
			list, err := client.ListSchemas(ctx)
			return func(m *ui) { m.setWorkflows(list) }, err
		}
	case uiRun: // also after the end, since a retry can continue the same run
		id := m.runID
		fetch = func(ctx context.Context) (func(*ui), error) {
			trace, err := client.GetWorkflowTrace(ctx, id)
			return func(m *ui) { m.trace = trace }, err
		}
	default:
		return nil
	}
	m.loading = true
	parent := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, uiTimeout)
		defer cancel()
		apply, err := fetch(ctx)
		return uiLoaded{view: view, err: err, apply: apply}
	}
}

// setRuns keeps the cursor on the same run when newer ones arrive.
func (m *ui) setRuns(list *fuse.ExecutionList) {
	selected := ""
	if run := m.selectedRun(); run != nil {
		selected = run.WorkflowID
	}
	m.runs, m.totalRuns = list.Items, list.Total
	m.follow(uiRuns, slices.IndexFunc(m.runs, func(r fuse.ExecutionSummary) bool { return r.WorkflowID == selected }))
}

func (m *ui) setWorkflows(list *fuse.SchemaList) {
	selected := ""
	if w := m.selectedWorkflow(); w != nil {
		selected = w.SchemaID
	}
	m.workflows = list.Items
	m.follow(uiWorkflows, slices.IndexFunc(m.workflows, func(w fuse.SchemaSummary) bool { return w.SchemaID == selected }))
}

func (m *ui) follow(screen uiScreen, index int) {
	if index >= 0 && m.cursor[screen] > 0 { // at the top, stay at the top and see the new ones
		m.cursor[screen] = index
	}
	m.cursor[screen] = max(0, min(m.cursor[screen], m.count(screen)-1))
}

func (m *ui) count(screen uiScreen) int {
	switch screen {
	case uiRuns:
		return len(m.runs)
	case uiWorkflows:
		return len(m.workflows)
	default:
		return len(m.servers)
	}
}

func (m *ui) selectedRun() *fuse.ExecutionSummary {
	if i := m.cursor[uiRuns]; i < len(m.runs) {
		return &m.runs[i]
	}
	return nil
}

func (m *ui) selectedWorkflow() *fuse.SchemaSummary {
	if i := m.cursor[uiWorkflows]; i < len(m.workflows) {
		return &m.workflows[i]
	}
	return nil
}

// currentRun is the run an action works on, and its state.
func (m *ui) currentRun() (id, state string) {
	if m.screen == uiRun {
		if m.trace == nil {
			return "", ""
		}
		return m.runID, m.trace.Status
	}
	if run := m.selectedRun(); m.screen == uiRuns && run != nil {
		return run.WorkflowID, run.State
	}
	return "", ""
}

func (m *ui) press(key tea.KeyPressMsg) tea.Cmd {
	name := key.String()
	if name == "ctrl+c" {
		return tea.Quit
	}
	m.note = ""
	switch {
	case m.starting != "":
		return m.pressInInput(key)
	case m.question != nil:
		question := m.question
		m.question = nil
		if name == "y" {
			return question.do
		}
		m.note = faint("Nothing was done.")
		return nil
	}
	switch name {
	case "q":
		return tea.Quit
	case "tab":
		return m.show((m.tab() + 1) % uiTabs)
	case "shift+tab":
		return m.show((m.tab() + uiTabs - 1) % uiTabs)
	case "1", "2", "3":
		return m.show(uiScreen(name[0] - '1'))
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		m.move(-m.bodyHeight())
	case "pgdown", "space":
		m.move(m.bodyHeight())
	case "home", "g":
		m.move(-m.lines())
	case "end", "G":
		m.move(m.lines())
	case "enter":
		return m.open()
	case "esc", "backspace":
		return m.back()
	default:
		return m.act(name)
	}
	return nil
}

func (m *ui) tab() uiScreen {
	if m.screen == uiRun {
		return uiRuns
	}
	return m.screen
}

func (m *ui) lines() int {
	if m.screen == uiRun {
		return len(m.traceLines())
	}
	return m.count(m.screen)
}

func (m *ui) move(by int) {
	if m.screen == uiRun {
		m.scroll = max(0, min(m.scroll+by, m.lines()-m.bodyHeight()))
		return
	}
	m.cursor[m.screen] = max(0, min(m.cursor[m.screen]+by, m.lines()-1))
}

func (m *ui) open() tea.Cmd {
	switch m.screen {
	case uiRuns:
		if run := m.selectedRun(); run != nil {
			return m.openRun(run.WorkflowID)
		}
	case uiWorkflows:
		if w := m.selectedWorkflow(); w != nil {
			m.onlySchema, m.onlyFailed = w.SchemaID, false
			m.runs, m.cursor[uiRuns] = nil, 0
			return m.show(uiRuns)
		}
	case uiServers:
		return m.useServer(m.servers[m.cursor[uiServers]])
	}
	return nil
}

func (m *ui) back() tea.Cmd {
	switch {
	case m.screen == uiRun:
		return m.show(uiRuns)
	case m.screen == uiRuns && (m.onlySchema != "" || m.onlyFailed):
		m.onlySchema, m.onlyFailed = "", false
		m.runs, m.cursor[uiRuns] = nil, 0
		return m.show(uiRuns)
	}
	return nil
}

// useServer goes to another engine, for this window only.
func (m *ui) useServer(server cliconfig.Server) tea.Cmd {
	store, err := cliconfig.DefaultStore()
	if err != nil {
		m.note = red(err.Error())
		return nil
	}
	t, err := withKey(store, server)
	var client *fuse.Client
	if err == nil {
		client, err = t.client()
	}
	if err != nil {
		m.note = red(err.Error())
		return nil
	}
	m.target, m.client = t, client
	m.runs, m.workflows, m.trace, m.onlySchema, m.onlyFailed = nil, nil, nil, "", false
	m.cursor[uiRuns], m.cursor[uiWorkflows] = 0, 0
	m.note = faint("Only in this window. For the other commands: fuse servers use " + server.Name)
	return m.show(uiRuns)
}

func (m *ui) act(key string) tea.Cmd {
	id, state := m.currentRun()
	ended := fuse.IsTerminalState(state)
	switch {
	case key == "f" && m.screen == uiRuns:
		m.onlyFailed = !m.onlyFailed
		m.runs, m.cursor[uiRuns] = nil, 0
		return m.show(uiRuns)
	case key == "d" && m.screen == uiRun:
		m.full, m.scroll = !m.full, 0
	case key == "r" && m.screen == uiWorkflows:
		return m.askInput()
	case id == "":
	case key == "c" && ended:
		m.note = yellow("This run has already ended.")
	case key == "c":
		m.confirm("Cancel the run "+id, func(ctx context.Context, client fuse.API) (uiDone, error) {
			_, err := client.CancelWorkflow(ctx, id, "")
			return uiDone{note: "Cancelled."}, err
		})
	case key == "t" && state != fuse.StateError:
		m.note = yellow("Only a failed run can be retried. To run it again: p")
	case key == "t":
		m.confirm("Go on with the run "+id+" from the step that failed", func(ctx context.Context, client fuse.API) (uiDone, error) {
			res, err := client.RetryWorkflow(ctx, id, fuse.RetryWorkflowRequest{Strategy: fuse.RetryFromFailed})
			if err != nil {
				return uiDone{}, err
			}
			return uiDone{note: "Retrying.", openRun: cmp.Or(res.NewWorkflowID, id)}, nil
		})
	case key == "p" && !ended:
		m.note = yellow("This run has not ended yet.")
	case key == "p":
		m.confirm("Run "+id+" again from the beginning, with all its effects", func(ctx context.Context, client fuse.API) (uiDone, error) {
			res, err := client.ReplayWorkflow(ctx, id, fuse.ReplayWorkflowRequest{})
			if err != nil {
				return uiDone{}, withFieldProblems(err)
			}
			return uiDone{note: "Started a new run.", openRun: res.WorkflowID}, nil
		})
	}
	return nil
}

// confirm asks first. The question names the engine, since this may be production.
func (m *ui) confirm(what string, do func(ctx context.Context, client fuse.API) (uiDone, error)) {
	m.question = &uiQuestion{text: fmt.Sprintf("%s on %s?", what, m.target), do: m.action(do)}
}

func (m *ui) action(do func(ctx context.Context, client fuse.API) (uiDone, error)) tea.Cmd {
	parent, client, t := m.ctx, m.client, m.target
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, uiTimeout)
		defer cancel()
		done, err := do(ctx, client)
		if err == nil && done.openRun != "" {
			_ = saveLastRun(t, done.openRun) // only a shortcut of fuse runs
		}
		done.server, done.err = t.URL, err
		return done
	}
}

func (m *ui) askInput() tea.Cmd {
	w := m.selectedWorkflow()
	if w == nil {
		return nil
	}
	m.starting = w.SchemaID
	m.input = textinput.New()
	m.input.Prompt = "input: "
	m.input.SetValue("{}")
	m.input.SetCursor(1)
	m.input.SetWidth(max(10, m.width-len(m.input.Prompt)-1))
	return m.input.Focus()
}

func (m *ui) pressInInput(key tea.KeyPressMsg) tea.Cmd {
	switch key.String() {
	case "esc":
		m.starting = ""
		m.note = faint("Nothing was done.")
		return nil
	case "enter":
		value := m.input.Value()
		if value == "-" { // the standard input is the keyboard here
			value = "{}"
		}
		input, err := readInput(nil, value)
		if err != nil {
			m.note = red(err.Error())
			return nil
		}
		schemaID := m.starting
		m.starting = ""
		return m.action(func(ctx context.Context, client fuse.API) (uiDone, error) {
			run, err := client.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: schemaID, Input: input})
			if err != nil {
				return uiDone{}, withFieldProblems(err)
			}
			return uiDone{note: "Started.", openRun: run.WorkflowID}, nil
		})
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(key)
	return cmd
}
