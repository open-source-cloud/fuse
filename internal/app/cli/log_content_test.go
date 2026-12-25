package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/app/di"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
)

// Runs the engine with every log level on. What a workflow receives, passes on or fails with stays
// in the execution trace, which needs an API key, and must not reach the log.
func TestEngine_KeepsWorkflowContentOutOfTheLog(t *testing.T) {
	const private = "private-value-7f3a"
	node := func(id, function string) map[string]any { return map[string]any{"id": id, "function": function} }
	flow := func(from, to string) map[string]any {
		return map[string]any{"source": "flow", "variable": from, "mapTo": to}
	}
	chain := func(id, function string, input ...map[string]any) map[string]any {
		return map[string]any{
			"id": id, "name": id,
			"nodes": []any{node("start", "fuse/pkg/debug/nil"), node("step", function)},
			"edges": []any{map[string]any{"id": "e1", "from": "start", "to": "step", "input": input}},
		}
	}
	runs := []struct {
		schema map[string]any
		status string
	}{
		{chain("log-ok", "fuse/pkg/debug/fail", flow("start.name", "message"),
			map[string]any{"source": "schema", "value": 0, "mapTo": "failCount"}), "finished"},
		{chain("log-step-fails", "fuse/pkg/debug/fail", flow("start.name", "message"),
			map[string]any{"source": "schema", "value": 1, "mapTo": "failCount"}), "error"},
		{chain("log-wrong-type", "fuse/pkg/debug/fail", flow("start.name", "failCount")), "error"},
	}

	// Arrange: an engine in memory that writes its log to a file
	out, err := os.Create(filepath.Join(t.TempDir(), "engine.log"))
	require.NoError(t, err)
	stdout, logger, level := os.Stdout, log.Logger, zerolog.GlobalLevel()
	os.Stdout = out
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	t.Cleanup(func() {
		os.Stdout, log.Logger = stdout, logger
		zerolog.SetGlobalLevel(level)
		_ = out.Close()
	})
	cfg := config.Instance()
	before := *cfg
	t.Cleanup(func() { *cfg = before })
	cfg.Params.LogLevel = "trace"
	cfg.Server.Host, cfg.Server.Port = "127.0.0.1", freePort(t)

	var graphs services.GraphService
	app := fx.New(di.AllModules, fx.Populate(&graphs))
	require.NoError(t, app.Start(t.Context()))
	client, base := &http.Client{Timeout: 10 * time.Second}, "http://127.0.0.1:"+cfg.Server.Port
	require.NoError(t, workflowWaitHealth(client, base))

	// Act
	for _, run := range runs {
		id := run.schema["id"].(string)
		spec, err := json.Marshal(run.schema)
		require.NoError(t, err)
		schema, err := workflow.NewGraphSchemaFromJSON(spec)
		require.NoError(t, err)
		_, err = graphs.Upsert(id, schema)
		require.NoError(t, err)

		wfID := triggerWithInput(t, client, base, id, map[string]any{"name": private})
		status, err := workflowWaitTerminal(client, base, wfID)
		require.NoError(t, err)
		require.Equal(t, run.status, status, id)
	}
	require.NoError(t, app.Stop(t.Context()))

	// Assert
	logged, err := os.ReadFile(out.Name())
	require.NoError(t, err)
	for _, run := range runs {
		assert.Contains(t, string(logged), "of schema "+run.schema["id"].(string)+" ended: "+run.status, "the log of the engine was captured")
	}
	for line := range bytes.Lines(logged) {
		assert.NotContains(t, string(line), private)
	}
}

func triggerWithInput(t *testing.T, client *http.Client, base, schemaID string, input map[string]any) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"schemaID": schemaID, "input": input})
	require.NoError(t, err)
	resp, err := client.Post(base+"/v1/workflows/trigger", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(answer))
	var started struct {
		WorkflowID string `json:"workflowId"`
	}
	require.NoError(t, json.Unmarshal(answer, &started))
	return started.WorkflowID
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	_, port, err := net.SplitHostPort(l.Addr().String())
	require.NoError(t, err)
	return port
}
