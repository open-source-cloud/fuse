package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type echoInput struct {
	Text string `json:"text"`
}

// newMCPEngine is an engine with one MCP tool, which needs testKey.
func newMCPEngine(t *testing.T) *httptest.Server {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "fuse", Version: "9"}, &mcp.ServerOptions{Instructions: "Operate the engine."})
	mcp.AddTool(server, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, in echoInput) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "engine says " + in.Text}}}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer "+testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(engine.Close)
	return engine
}

// connectAgent connects an agent through serveMCP, as "fuse mcp serve" does.
func connectAgent(t *testing.T, engine target) *mcp.ClientSession {
	t.Helper()
	agentSide, bridgeSide := mcp.NewInMemoryTransports()
	go func() { _ = serveMCP(t.Context(), engine, bridgeSide) }()
	agent, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(t.Context(), agentSide, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = agent.Close() })
	return agent
}

func TestMCPServe_PassesTheToolsOfTheEngine(t *testing.T) {
	engine := newMCPEngine(t)
	agent := connectAgent(t, target{Name: "production", URL: engine.URL, Key: testKey})

	assert.Contains(t, agent.InitializeResult().Instructions, "This is the engine production")
	assert.Contains(t, agent.InitializeResult().Instructions, "Operate the engine.")
	tools, err := agent.ListTools(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, tools.Tools, 1)

	result, err := agent.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo", Arguments: echoInput{Text: "hi"}})
	require.NoError(t, err)
	assert.False(t, result.IsError)
	assert.Equal(t, "engine says hi", result.Content[0].(*mcp.TextContent).Text)

	result, err = agent.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": 1}})
	require.NoError(t, err)
	assert.True(t, result.IsError, "the engine checks the input")
}

func TestMCPServe_WithARefusedKey(t *testing.T) {
	engine := newMCPEngine(t)
	_, bridgeSide := mcp.NewInMemoryTransports()

	err := serveMCP(t.Context(), target{URL: engine.URL, Key: "wrong"}, bridgeSide)

	assert.Equal(t, exitServer, exitCode(err))
	assert.Contains(t, err.Error(), "fuse doctor")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestKeyTransport_KeepsTheKeyFromOtherAddresses(t *testing.T) {
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Get("Authorization") }))
	defer other.Close()
	client := http.Client{Transport: keyTransport{key: testKey, origin: "https://fuse.example.com"}}

	resp, err := client.Get(other.URL)

	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Empty(t, got)
}

// newAgentHome gives the test a home folder and agents that only write down how they were called.
func newAgentHome(t *testing.T) (home, calls string) {
	t.Helper()
	newComputer(t)
	home = t.TempDir()
	calls = filepath.Join(home, "calls")
	programs := t.TempDir()
	for _, name := range []string{agentClaude, "codex", "gemini"} {
		script := "#!/bin/sh\necho " + name + " \"$@\" >> '" + calls + "'\n"
		require.NoError(t, os.WriteFile(filepath.Join(programs, name), []byte(script), 0o700)) //nolint:gosec // G306: it must run
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PATH", programs)
	_, _, err := runCLI(t, nil, "servers", "add", "production", "https://fuse.example.com", "--no-key", "--no-check")
	require.NoError(t, err)
	return home, calls
}

func TestMCPInstall_WithoutYesChangesNothing(t *testing.T) {
	for _, agent := range mcpAgents {
		t.Run(agent, func(t *testing.T) {
			home, calls := newAgentHome(t)

			out, _, err := runCLI(t, nil, "mcp", "install", agent)

			assert.Equal(t, exitUsage, exitCode(err))
			assert.Contains(t, out, "production (https://fuse.example.com)")
			assert.Contains(t, out, "SKILL.md")
			assert.NoFileExists(t, calls)
			files, err := os.ReadDir(home)
			require.NoError(t, err)
			assert.Empty(t, files)
		})
	}
}

func TestMCPInstall_RunsTheCommandOfTheAgent(t *testing.T) {
	program, err := os.Executable()
	require.NoError(t, err)
	tests := map[string]struct{ call, skill string }{
		"claude": {"claude mcp add --scope user fuse -- " + program + " mcp serve production\n", ".claude/skills/fuse/SKILL.md"},
		"codex":  {"codex mcp add fuse -- " + program + " mcp serve production\n", ".agents/skills/fuse/SKILL.md"},
		"gemini": {"gemini mcp add --scope user fuse " + program + " mcp serve production\n", ".agents/skills/fuse/SKILL.md"},
	}
	for agent, want := range tests {
		t.Run(agent, func(t *testing.T) {
			home, calls := newAgentHome(t)

			_, _, err := runCLI(t, nil, "mcp", "install", agent, "--yes")

			require.NoError(t, err)
			called, err := os.ReadFile(calls)
			require.NoError(t, err)
			assert.Equal(t, want.call, string(called))
			skill, err := os.ReadFile(filepath.Join(home, want.skill))
			require.NoError(t, err)
			assert.Equal(t, agentSkill, string(skill))
		})
	}
}

func TestMCPInstall_ReplacesTheOneClaudeHas(t *testing.T) {
	home, calls := newAgentHome(t)
	settings := `{"mcpServers":{"fuse":{"type":"http","url":"https://old.example.com/mcp"}}}`
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude.json"), []byte(settings), 0o600))

	_, _, err := runCLI(t, nil, "mcp", "install", "claude", "--yes", "--no-skill")

	require.NoError(t, err)
	called, err := os.ReadFile(calls)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(called), "claude mcp remove --scope user fuse\nclaude mcp add "))
	assert.NoDirExists(t, filepath.Join(home, ".claude"))
}

func TestMCPInstall_CursorKeepsTheRestOfTheFile(t *testing.T) {
	home, _ := newAgentHome(t)
	path := filepath.Join(home, ".cursor", "mcp.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(`{"z":1,"mcpServers":{"other":{"command":"x","env":{"TOKEN":"hidden"}}}}`), 0o600))

	out, _, err := runCLI(t, nil, "mcp", "install", "cursor", "--yes")

	require.NoError(t, err)
	assert.NotContains(t, out, "hidden")
	program, err := os.Executable()
	require.NoError(t, err)
	changed, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"z":1,"mcpServers":{"other":{"command":"x","env":{"TOKEN":"hidden"}},
		"fuse":{"command":"`+program+`","args":["mcp","serve","production"]}}}`, string(changed))

	out, _, err = runCLI(t, nil, "mcp", "install", "cursor")
	require.NoError(t, err)
	assert.Contains(t, out, "Nothing to change")
}

func TestMCPInstall_LeavesASettingsFileItCannotRead(t *testing.T) {
	home, _ := newAgentHome(t)
	path := filepath.Join(home, ".cursor", "mcp.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("{ // mine\n}"), 0o600))

	_, _, err := runCLI(t, nil, "mcp", "install", "cursor", "--yes")

	require.ErrorContains(t, err, "left alone")
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "{ // mine\n}", string(content))
}

func TestMCPInstall_RefusesWhatItCannotSetUp(t *testing.T) {
	tests := map[string]struct {
		args []string
		want string
	}{
		"unknown agent":       {[]string{"mcp", "install", "other"}, "invalid argument"},
		"address":             {[]string{"mcp", "install", "claude", "--server", "https://new.example.com"}, "is not saved"},
		"name like an option": {[]string{"mcp", "install", "claude", "--name=--scope"}, "may have letters"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, calls := newAgentHome(t)

			_, _, err := runCLI(t, nil, append(tt.args, "--yes")...)

			require.ErrorContains(t, err, tt.want)
			assert.Equal(t, exitUsage, exitCode(err))
			assert.NoFileExists(t, calls)
		})
	}
}

func TestSkill_ExampleIsAValidWorkflow(t *testing.T) {
	_, rest, found := strings.Cut(agentSkill, "```json\n")
	require.True(t, found)
	example, _, found := strings.Cut(rest, "```")
	require.True(t, found)

	problems, err := offlineValidator()(nil, []byte(example))

	require.NoError(t, err)
	assert.Empty(t, problems)
}
