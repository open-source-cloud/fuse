package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

const testKey = "fuse_id_secret"

// newComputer gives the test its own configuration file and an in-memory keychain.
func newComputer(t *testing.T) string {
	t.Helper()
	keyring.MockInit()
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv(cliconfig.PathEnv, path)
	t.Setenv(serverEnv, "")
	t.Setenv(apiKeyEnv, "")
	return path
}

// runCLI runs a command as a script does and returns its output, its messages and its error.
func runCLI(t *testing.T, stdin io.Reader, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, messages bytes.Buffer
	cmd := newRoot()
	cmd.SetArgs(args)
	cmd.SetIn(stdin)
	cmd.SetOut(&out)
	cmd.SetErr(&messages)
	err = cmd.ExecuteContext(t.Context())
	return out.String(), messages.String(), err
}

// newFakeEngine answers like an engine that needs testKey, which may only read when readOnly is set.
func newFakeEngine(t *testing.T, readOnly bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, status int, body string) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	withKey := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+testKey {
				reply(w, http.StatusUnauthorized, `{"code":"UNAUTHORIZED","message":"invalid API key"}`)
				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, `{"message":"OK"}`) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, `{"status":"ready","checks":{}}`)
	})
	mux.HandleFunc("GET /v1/environments", withKey(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, `{"items":[]}`)
	}))
	mux.HandleFunc("POST /v1/workflows/fuse-doctor/cancel", withKey(func(w http.ResponseWriter, _ *http.Request) {
		if readOnly {
			reply(w, http.StatusForbidden, `{"code":"FORBIDDEN","message":"API key lacks the write scope"}`)
			return
		}
		reply(w, http.StatusNotFound, `{"code":"ENTITY_NOT_FOUND"}`)
	}))
	mux.HandleFunc("POST /mcp", withKey(func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, `{}`) }))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestServersAdd_ChecksAndSavesTheKey(t *testing.T) {
	path := newComputer(t)
	engine := newFakeEngine(t, false)

	stdout, _, err := runCLI(t, strings.NewReader(testKey+"\n"), "servers", "add", "prod", engine.URL+"/", "--key-stdin")

	require.NoError(t, err)
	assert.NotContains(t, stdout, testKey)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), testKey)
	got, err := resolveTarget("")
	require.NoError(t, err)
	assert.Equal(t, target{Name: "prod", URL: engine.URL, Key: testKey, KeyFrom: "the keychain"}, got)
}

func TestServersAdd_DoesNotSaveAKeyTheEngineRefuses(t *testing.T) {
	path := newComputer(t)
	engine := newFakeEngine(t, false)

	_, _, err := runCLI(t, strings.NewReader("wrong"), "servers", "add", "prod", engine.URL, "--key-stdin")

	require.Error(t, err)
	assert.Equal(t, exitServer, exitCode(err))
	assert.NoFileExists(t, path)
}

func TestServersAdd_AsksForAKeyWhenTheEngineNeedsOne(t *testing.T) {
	newComputer(t)
	engine := newFakeEngine(t, false)

	_, _, err := runCLI(t, nil, "servers", "add", "prod", engine.URL, "--no-key")

	require.ErrorContains(t, err, "needs an API key")
	assert.Equal(t, exitServer, exitCode(err))
}

func TestServers_ListNeverHasTheKey(t *testing.T) {
	newComputer(t)
	_, _, err := runCLI(t, strings.NewReader(testKey), "servers", "add", "prod", "https://fuse.example.com", "--key-stdin", "--key-in-file", "--no-check")
	require.NoError(t, err)

	stdout, _, err := runCLI(t, nil, "servers", "--json")

	require.NoError(t, err)
	assert.JSONEq(t, `[
		{"name":"prod","url":"https://fuse.example.com","current":true,"keyIn":"file"},
		{"name":"local","url":"http://localhost:9090","current":false}
	]`, stdout)
}

func TestResolveTarget_Order(t *testing.T) {
	newComputer(t)
	for _, name := range []string{"one", "two", "three"} {
		_, _, err := runCLI(t, strings.NewReader("key-"+name), "servers", "add", name, "https://"+name+".example.com", "--key-stdin", "--no-check")
		require.NoError(t, err)
	}
	key := func(flag string) string {
		got, err := resolveTarget(flag)
		require.NoError(t, err)
		return got.URL + " " + got.Key
	}

	assert.Equal(t, "https://one.example.com key-one", key(""), "the current server")
	t.Setenv(serverEnv, "two")
	assert.Equal(t, "https://two.example.com key-two", key(""), "the variable wins over the current server")
	assert.Equal(t, "https://three.example.com key-three", key("three"), "the flag wins over the variable")
	assert.Equal(t, "https://three.example.com key-three", key("https://three.example.com/"), "a saved address has its key")
	assert.Equal(t, "https://other.example.com ", key("https://other.example.com"), "another address gets no saved key")
	t.Setenv(apiKeyEnv, "from-env")
	assert.Equal(t, "https://three.example.com from-env", key("three"))
}

func TestResolveTarget_WithoutAnythingIsLocal(t *testing.T) {
	newComputer(t)

	got, err := resolveTarget("")

	require.NoError(t, err)
	assert.Equal(t, target{Name: cliconfig.LocalName, URL: cliconfig.LocalURL}, got)
}

func TestDiff_NamesTheServerOutsideOfTheOutput(t *testing.T) {
	newComputer(t)

	stdout, stderr, err := runCLI(t, nil, "diff", t.TempDir(), "--server", "https://fuse.example.com")

	require.ErrorContains(t, err, "no .json files")
	assert.Contains(t, stderr, "https://fuse.example.com")
	assert.NotContains(t, stdout, "https://fuse.example.com")
}

func TestExitCodes_OfWrongUse(t *testing.T) {
	newComputer(t)
	for _, args := range [][]string{
		{"servers", "add", "prod"},
		{"servers", "add", "prod", "fuse.example.com"},
		{"servers", "use", "nobody"},
		{"doctor", "--nope"},
		{"nope"},
		{"server", "add"},
	} {
		_, _, err := runCLI(t, nil, args...)
		assert.Equal(t, exitUsage, exitCode(err), args)
	}
}

func doctorStatus(t *testing.T, args ...string) (map[string]string, error) {
	t.Helper()
	stdout, _, err := runCLI(t, nil, append([]string{"doctor", "--json"}, args...)...)
	var checks []check
	require.NoError(t, json.Unmarshal([]byte(stdout), &checks))
	status := map[string]string{}
	for _, c := range checks {
		if c.Name != "Tesseract" && c.Name != "FFmpeg" { // depend on the computer
			status[c.Name] = c.Status
		}
	}
	return status, err
}

func TestDoctor(t *testing.T) {
	newComputer(t)
	engine := newFakeEngine(t, false)
	reader := newFakeEngine(t, true)
	stopped := httptest.NewServer(http.NotFoundHandler())
	stopped.Close()
	other := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(other.Close)

	tests := []struct {
		name   string
		server string
		key    string
		want   map[string]string
		fails  bool
	}{
		{
			name: "all well", server: engine.URL, key: testKey,
			want: map[string]string{"Saved servers": checkOK, "Server": checkOK, "Engine": checkOK, "API key": checkOK, "Readiness": checkOK, "MCP": checkOK},
		},
		{
			name: "key that only reads", server: reader.URL, key: testKey,
			want: map[string]string{"Saved servers": checkOK, "Server": checkOK, "Engine": checkOK, "API key": checkWarning, "Readiness": checkOK, "MCP": checkOK},
		},
		{
			name: "refused key", server: engine.URL, key: "wrong", fails: true,
			want: map[string]string{"Saved servers": checkOK, "Server": checkOK, "Engine": checkOK, "API key": checkFailed},
		},
		{
			name: "no engine", server: stopped.URL, fails: true,
			want: map[string]string{"Saved servers": checkOK, "Server": checkOK, "Engine": checkFailed},
		},
		{
			name: "another program", server: other.URL, fails: true,
			want: map[string]string{"Saved servers": checkOK, "Server": checkOK, "Engine": checkFailed},
		},
		{
			name: "unknown name", server: "nobody", fails: true,
			want: map[string]string{"Saved servers": checkOK, "Server": checkFailed},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(apiKeyEnv, tt.key)
			got, err := doctorStatus(t, "--server", tt.server)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.fails, err != nil)
		})
	}
}

func TestDoctor_FindsAKeyOthersCanRead(t *testing.T) {
	path := newComputer(t)
	_, _, err := runCLI(t, strings.NewReader(testKey), "servers", "add", "prod", "https://fuse.example.com", "--key-stdin", "--key-in-file", "--no-check")
	require.NoError(t, err)
	require.NoError(t, os.Chmod(path, 0o644))
	store, err := cliconfig.DefaultStore()
	require.NoError(t, err)
	cfg, err := store.Load()
	require.NoError(t, err)

	assert.Equal(t, checkFailed, checkSavedServers(store, cfg).Status)
}
