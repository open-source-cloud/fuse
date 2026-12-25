package cli

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// uiScreenTest is a person at the screen. It runs what the screen starts at once, without the clock.
type uiScreenTest struct {
	t      *testing.T
	screen *ui
	quit   bool
}

func openUI(t *testing.T, engine *runsEngine) *uiScreenTest {
	t.Helper()
	at := target{Name: "production", URL: engine.URL}
	client, err := at.client()
	require.NoError(t, err)
	s := &uiScreenTest{t: t, screen: newUI(t.Context(), at, client, []cliconfig.Server{{Name: "production", URL: engine.URL}, {Name: "local", URL: engine.URL + "/other"}})}
	s.run(s.screen.load())
	return s
}

func (s *uiScreenTest) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.QuitMsg:
		s.quit = true
	case uiLoaded, uiDone:
		_, next := s.screen.Update(msg)
		s.run(next)
	}
}

func (s *uiScreenTest) press(keys ...string) *uiScreenTest {
	special := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "down": tea.KeyDown, "backspace": tea.KeyBackspace}
	for _, key := range keys {
		msg := tea.KeyPressMsg{Text: key, Code: []rune(key)[0]}
		if code, ok := special[key]; ok {
			msg = tea.KeyPressMsg{Code: code}
		}
		_, cmd := s.screen.Update(msg)
		s.run(cmd)
	}
	return s
}

func (s *uiScreenTest) text() string { return s.screen.View().Content }

func requestsTo(engine *runsEngine, path string) (found []string) {
	for _, request := range engine.requests {
		if strings.HasPrefix(request, path) {
			found = append(found, request)
		}
	}
	return found
}

func TestUI_ShowsTheRunsAndTheirSteps(t *testing.T) {
	newComputer(t)
	screen := openUI(t, newRunsEngine(t, failedTrace))

	assert.Contains(t, screen.text(), "production")
	assert.Contains(t, screen.text(), "> finished  orders")
	assert.Contains(t, screen.text(), "the last 1 of 5 runs")

	screen.press("enter")
	assert.Contains(t, screen.text(), "first")
	assert.NotContains(t, screen.text(), "\x1b[2J", "text of a workflow cannot clear the screen")

	screen.press("esc")
	assert.Contains(t, screen.text(), "> finished  orders")
	assert.True(t, screen.press("q").quit)
}

func TestUI_AsksBeforeItChangesARun(t *testing.T) {
	tests := map[string]struct {
		trace, key, path string
	}{
		"cancel": {runningTrace, "c", "/v1/workflows/run-1/cancel"},
		"retry":  {failedTrace, "t", "/v1/workflows/run-1/retry"},
		"replay": {finishedTrace, "p", "/v1/workflows/run-1/replay"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			newComputer(t)
			engine := newRunsEngine(t, tt.trace)
			screen := openUI(t, engine).press("enter", tt.key)
			assert.Contains(t, screen.text(), "run-1")
			assert.Contains(t, screen.text(), "on production")

			screen.press("n")
			assert.Empty(t, requestsTo(engine, tt.path))
			assert.Contains(t, screen.text(), "Nothing was done.")

			screen.press(tt.key, "y")
			assert.Len(t, requestsTo(engine, tt.path), 1)
		})
	}
}

func TestUI_DoesNotCancelARunThatEnded(t *testing.T) {
	newComputer(t)
	engine := newRunsEngine(t, finishedTrace)

	screen := openUI(t, engine).press("c", "y")

	assert.Empty(t, requestsTo(engine, "/v1/workflows/run-1/cancel"))
	assert.Nil(t, screen.screen.question)
}

func TestUI_RunsAWorkflowWithAnInput(t *testing.T) {
	newComputer(t)
	engine := newRunsEngine(t, finishedTrace)
	screen := openUI(t, engine).press("tab", "r")
	assert.Contains(t, screen.text(), "run orders on production")

	screen.press("x", "enter")
	assert.Empty(t, requestsTo(engine, "/v1/workflows/trigger"), "the input is not JSON")
	assert.Contains(t, screen.text(), "not valid JSON")

	screen.press("backspace", "\"", "q", "\"", ":", "1", "enter")
	require.Len(t, requestsTo(engine, "/v1/workflows/trigger"), 1)
	assert.Contains(t, requestsTo(engine, "/v1/workflows/trigger")[0], `"input":{"q":1}`)
	assert.False(t, screen.quit, "q is a letter here")
	assert.Contains(t, screen.text(), "Run run-1")
}

func TestUI_FiltersTheRuns(t *testing.T) {
	newComputer(t)
	engine := newRunsEngine(t, finishedTrace)

	screen := openUI(t, engine).press("f", "2", "enter")

	assert.Contains(t, strings.Join(engine.requests, "\n"), "status=error")
	assert.Contains(t, engine.requests[len(engine.requests)-1], "schemaId=orders")
	assert.Contains(t, screen.text(), "of orders")
}

func TestUI_DropsAnAnswerForAnotherScreen(t *testing.T) {
	newComputer(t)
	screen := openUI(t, newRunsEngine(t, finishedTrace))
	late := screen.screen.load()

	screen.press("3")
	screen.run(late)

	assert.Contains(t, screen.text(), "local")
	assert.Contains(t, screen.text(), "shown here")
}

func TestUI_ServerIsOnlyForTheWindow(t *testing.T) {
	newComputer(t)
	engine := newRunsEngine(t, finishedTrace)

	screen := openUI(t, engine).press("3", "down", "enter")

	assert.Equal(t, engine.URL+"/other", screen.screen.target.URL)
	store, err := cliconfig.DefaultStore()
	require.NoError(t, err)
	cfg, err := store.Load()
	require.NoError(t, err)
	assert.Empty(t, cfg.Current)
}

func TestUI_FitsASmallTerminal(t *testing.T) {
	newComputer(t)
	screen := openUI(t, newRunsEngine(t, finishedTrace))

	_, _ = screen.screen.Update(tea.WindowSizeMsg{Width: 20, Height: 8})

	lines := strings.Split(screen.text(), "\n")
	assert.Len(t, lines, 8)
	for _, line := range lines {
		assert.LessOrEqual(t, len([]rune(line)), 20)
	}
}

func TestUI_NeedsATerminal(t *testing.T) {
	newComputer(t)

	_, _, err := runCLI(t, nil, "ui")

	require.ErrorContains(t, err, "needs a terminal")
	assert.Equal(t, exitUsage, exitCode(err))
}
