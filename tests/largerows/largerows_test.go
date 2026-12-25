//go:build largerows

// Package largerows moves a large file of rows through a running engine and checks its memory. It is
// the first acceptance test of ADR-0090. Run it with `make test-large-rows`.
package largerows

import (
	"bufio"
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
)

const (
	defaultRows   = 1_000_000
	maxMemoryKB   = 512 * 1024
	loadTimeout   = 10 * time.Minute
	readyTimeout  = time.Minute
	pollInterval  = 500 * time.Millisecond
	table         = "large_rows"
	dataModel     = `{"type":"object","additionalProperties":false,"required":["code","name","amount"],"properties":{"code":{"type":"string","maxLength":20},"name":{"type":"string","maxLength":100},"city":{"type":"string","maxLength":60},"amount":{"type":"integer"}}}`
	csvHeader     = "code,name,city,amount\n"
	csvBufferSize = 1 << 20
)

type database struct{ driver, sqlDriver, dsn string }

// TestLargeRows_FromFileToTable loads the same CSV twice into each database: the second time changes
// nothing. The peak memory of the engine must stay under 512 MiB.
func TestLargeRows_FromFileToTable(t *testing.T) {
	rows, err := strconv.Atoi(cmp.Or(os.Getenv("LARGE_ROWS"), strconv.Itoa(defaultRows)))
	require.NoError(t, err)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeCSV(w, rows) }))
	t.Cleanup(source.Close)

	databases := []database{
		{driver: "postgres", sqlDriver: "pgx", dsn: requireEnv(t, "DB_POSTGRES_DSN")},
		{driver: "mysql", sqlDriver: "mysql", dsn: requireEnv(t, "DB_MYSQL_DSN")},
	}
	for _, db := range databases {
		t.Run(db.driver, func(t *testing.T) {
			t.Parallel()
			target := db.open(t)
			fuse := startEngine(t)
			fuse.put(t, "/v1/data-models/large-row", dataModel)
			fuse.put(t, "/v1/schemas/large-rows", loadWorkflow(t, db, source.URL))

			for range 2 {
				start := time.Now()
				fuse.run(t, "large-rows")
				t.Logf("%d rows in %s, peak memory %d MB", rows, time.Since(start).Round(time.Second), fuse.peakMemoryKB(t)/1024)

				var count, sum int
				require.NoError(t, target.QueryRow("SELECT COUNT(*), SUM(amount) FROM "+table).Scan(&count, &sum))
				require.Equal(t, rows, count)
				require.Equal(t, rows*(rows+1)/2, sum)
			}
			require.Less(t, fuse.peakMemoryKB(t), maxMemoryKB, "peak memory in KB")
		})
	}
}

func writeCSV(w io.Writer, rows int) {
	out := bufio.NewWriterSize(w, csvBufferSize)
	_, _ = out.WriteString(csvHeader)
	for i := 1; i <= rows; i++ {
		_, _ = fmt.Fprintf(out, "C%09d,\"Customer, number %d\",São Paulo,%d\n", i, i, i)
	}
	_ = out.Flush()
}

func requireEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	require.NotEmpty(t, value, "%s is not set", name)
	return value
}

// open connects to the target database and removes the table of an earlier run.
func (d database) open(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open(d.sqlDriver, d.dsn)
	require.NoError(t, err)
	drop := func() error {
		_, dropErr := db.Exec("DROP TABLE IF EXISTS " + table)
		return dropErr
	}
	require.NoError(t, drop())
	t.Cleanup(func() {
		_ = drop()
		_ = db.Close()
	})
	return db
}

func loadWorkflow(t *testing.T, d database, sourceURL string) string {
	t.Helper()
	target := map[string]any{"driver": d.driver, "dsn": d.dsn, "table": table, "dataModel": "large-row", "key": []string{"code"}}
	fixed := func(values map[string]any) []map[string]any {
		inputs := make([]map[string]any, 0, len(values)+1)
		for name, value := range values {
			inputs = append(inputs, map[string]any{"source": "schema", "mapTo": name, "value": value})
		}
		return inputs
	}
	edge := func(from, to string, inputs []map[string]any) map[string]any {
		return map[string]any{"id": from + "-" + to, "from": from, "to": to, "input": inputs}
	}
	body, err := json.Marshal(map[string]any{
		"id": "large-rows", "name": "Large rows",
		"nodes": []map[string]any{
			{"id": "start", "function": "fuse/pkg/debug/nil"},
			{"id": "download", "function": "fuse/pkg/http/download"},
			{"id": "read", "function": "fuse/pkg/sheet/csv-read"},
			{"id": "create", "function": "fuse/pkg/sql/create-table"},
			{"id": "load", "function": "fuse/pkg/sql/load-rows"},
		},
		"edges": []map[string]any{
			edge("start", "download", fixed(map[string]any{"url": sourceURL, "file": "large.csv", "maxBytes": 5_000_000_000, "timeout": 600})),
			edge("download", "read", fixed(map[string]any{"file": "large.csv", "output": "file"})),
			edge("read", "create", fixed(target)),
			edge("create", "load", append(fixed(target), map[string]any{"source": "flow", "variable": "read.rowsFile", "mapTo": "rowsFile"})),
		},
	})
	require.NoError(t, err)
	return string(body)
}

type engine struct {
	url string
	pid int
}

// startEngine runs the built server with its own files and its state in memory.
func startEngine(t *testing.T) engine {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	require.NoError(t, listener.Close())
	binary, err := filepath.Abs("../../bin/fuse")
	require.NoError(t, err)

	dir := t.TempDir()
	log, err := os.Create(filepath.Join(dir, "fuse.log"))
	require.NoError(t, err)
	cmd := exec.Command(binary, "server", "-p", port)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	// Without the addresses of the databases: the engine refuses steps that use its own.
	cmd.Env = append(os.Environ(), "DB_POSTGRES_DSN=", "DB_MYSQL_DSN=", "DATABASE_URL=", "DB_DRIVER=memory", "OBJECT_STORE_DRIVER=filesystem", "OBJECT_STORE_FS_BASE_PATH="+filepath.Join(dir, "files"))
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = log.Close()
		if t.Failed() {
			content, _ := os.ReadFile(log.Name())
			t.Logf("end of the engine's log:\n%s", content[max(0, len(content)-5000):])
		}
	})

	e := engine{url: "http://127.0.0.1:" + port, pid: cmd.Process.Pid}
	require.Eventually(t, func() bool {
		resp, getErr := http.Get(e.url + "/readyz")
		if getErr != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, readyTimeout, pollInterval, "the engine did not start")
	return e
}

func (e engine) request(t *testing.T, method, path, body string) map[string]any {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, e.url+path, bytes.NewBufferString(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Less(t, resp.StatusCode, http.StatusBadRequest, "%s %s: %s", method, path, content)
	var answer map[string]any
	require.NoError(t, json.Unmarshal(content, &answer))
	return answer
}

func (e engine) put(t *testing.T, path, body string) {
	t.Helper()
	e.request(t, http.MethodPut, path, body)
}

// run starts the workflow and waits until it has finished.
func (e engine) run(t *testing.T, schemaID string) {
	t.Helper()
	started := e.request(t, http.MethodPost, "/v1/workflows/trigger", `{"schemaID":"`+schemaID+`"}`)
	path := fmt.Sprintf("/v1/workflows/%v", started["workflowId"])
	for deadline := time.Now().Add(loadTimeout); time.Now().Before(deadline); time.Sleep(pollInterval) {
		switch status := e.request(t, http.MethodGet, path, "")["status"]; status {
		case "finished":
			return
		case "error", "cancelled":
			t.Fatalf("workflow is %v: %v", status, e.request(t, http.MethodGet, path+"/trace", ""))
		}
	}
	t.Fatalf("the workflow did not finish in %s", loadTimeout)
}

// peakMemoryKB is the most memory the engine has used since it started (Linux only).
func (e engine) peakMemoryKB(t *testing.T) int {
	t.Helper()
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", e.pid))
	require.NoError(t, err)
	_, after, found := strings.Cut(string(status), "VmHWM:")
	require.True(t, found)
	peak, err := strconv.Atoi(strings.Fields(after)[0])
	require.NoError(t, err)
	return peak
}
