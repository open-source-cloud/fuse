//go:build e2e && e2e_load

package e2e

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// The load test keeps starting workflows on every copy of the engine for a while, kills a copy now
// and then, and checks at the end that each accepted workflow ended as it should. Each workflow
// writes a row in a customer database, so work that was lost or done twice shows there and not only
// in what the engine says about itself. It needs E2E_SQL_DSN, and:
//
//	E2E_NODE_URLS        the copies, comma separated
//	E2E_NODE_CONTAINERS  their containers, in the same order
//	E2E_MAIL_URL         the test mailbox. Without it, the workflows that fail tell no one
//	E2E_LOAD_DURATION    how long to start workflows, 1m by default
//	E2E_LOAD_RATE        workflows per second, 5 by default
//	E2E_LOAD_KILL_EVERY  time between kills, with the copies taking turns. Empty kills none
//
// Run it with `make rehearsal-up rehearsal-test`.

const (
	loadDrain  = 3 * time.Minute
	loadReport = 30 * time.Second
	loadTable  = "load_runs"

	restBudget     = 4 * time.Minute
	restGoroutines = 50
	restHeap       = 40e6
)

type loadKind struct {
	name   string
	weight int
	want   string
	schema fuse.Schema
}

type loadRun struct {
	kind    *loadKind
	id      string
	started time.Time
	took    time.Duration
	status  string
}

type load struct {
	t     *testing.T
	urls  []string
	hc    *http.Client
	begun time.Time
	nodes []*fuse.Client
	idle  []idle
	open  float64 // workflows of the tests before that still wait for something

	mu       sync.Mutex
	runs     []*loadRun
	refused  int
	restarts int
}

// idle is what a copy uses before the load.
type idle struct{ goroutines, heap float64 }

func loadSetting(t *testing.T, name string, fallback time.Duration) time.Duration {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	require.NoError(t, err, name)
	return d
}

func newLoad(t *testing.T) *load {
	t.Helper()
	l := &load{t: t, hc: NewHTTPClient(), begun: time.Now()}
	for _, u := range strings.Split(requireEnv(t, "E2E_NODE_URLS"), ",") {
		require.NoError(t, WaitForHealth(l.hc, u))
		c, err := fuse.NewClient(u, fuse.WithHTTPClient(l.hc))
		require.NoError(t, err)
		l.urls, l.nodes = append(l.urls, u), append(l.nodes, c)
		l.open += l.gauge(u, "fuse_workflows_active")
		l.idle = append(l.idle, idle{l.gauge(u, "go_goroutines"), l.gauge(u, "go_memstats_heap_inuse_bytes")})
	}
	return l
}

// record is the step that writes the row of a run in the customer database.
func record(dsn string) step {
	return step{"record", "fuse/pkg/sql/exec", inputs{
		"driver": "mysql", "dsn": dsn,
		"sql": "INSERT INTO " + loadTable + " (run) VALUES (?)", "args": from("start.args"),
	}}
}

// loadKinds is a mix of what real workflows do: short ones after a webhook, documents that go to
// the bucket, loops, waits for an answer and failures that tell someone.
func loadKinds(dsn string, mail mailbox) []*loadKind {
	short := chain("load-short", step{"sum", fnSum, inputs{"values": []any{1, 2}}}, record(dsn))

	document := chain("load-document",
		step{"pdf", "fuse/pkg/document/to-pdf", inputs{
			"markdown": "# Gazette\n\n" + strings.Repeat("The act changes the rate of a tax from today on.\n\n", 40),
			"output":   "e2e/load/gazette.pdf",
		}},
		step{"text", "fuse/pkg/pdf/to-text", inputs{"file": from("pdf.file")}},
		step{"csv", "fuse/pkg/sheet/csv-write", inputs{
			"rows": []any{map[string]any{"act": "1", "tax": "ICMS"}}, "columns": []string{"act", "tax"}, "file": "e2e/load/acts.csv",
		}},
		step{"read", "fuse/pkg/sheet/csv-read", inputs{"file": from("csv.file")}},
		record(dsn))

	loop := chain("load-loop", step{"loop", "system/foreach", inputs{"items": []any{[]any{1}, []any{2}, []any{3}, []any{4}}, "concurrency": 2}})
	loop.Nodes = append(loop.Nodes, fuse.Node{ID: "add", Function: fnSum}, fuse.Node{ID: "record", Function: "fuse/pkg/sql/exec"})
	each, done := edge("loop", "add", inputs{"values": from("loop.item")}), edge("loop", "record", record(dsn).in)
	each.Conditional = &fuse.EdgeCondition{Name: "each", Value: "each"}
	done.Conditional = &fuse.EdgeCondition{Name: "done", Value: "done"}
	loop.Edges = append(loop.Edges, each, done)

	pause := chain("load-pause", step{"sleep", "system/sleep", inputs{"duration": "5s"}}, record(dsn))

	broken := chain("load-broken", record(dsn), step{"fail", fnFail, inputs{"failCount": 1, "message": "on purpose"}})
	if mail.url != "" {
		broken.OnFailure = &fuse.OnFailure{Notify: []fuse.FailureNotify{{Channel: "email", Input: mail.smtp(inputs{"to": "load@example.com"})}}}
	}

	return []*loadKind{
		{"short", 12, finished, short},
		{"document", 3, finished, document},
		{"loop", 2, finished, loop},
		{"pause", 2, finished, pause},
		{"broken", 1, failed, broken},
	}
}

// start triggers one workflow on a copy, and on the next one when that copy is down, with the same
// idempotency key, as a careful caller does.
func (l *load) start(kind *loadKind, n int) {
	key := fmt.Sprintf("load-%d-%d", l.begun.UnixNano(), n)
	req := fuse.TriggerWorkflowRequest{SchemaID: kind.schema.ID, IdempotencyKey: key, Input: map[string]any{"args": []any{key}}}
	for attempt := range len(l.nodes) * 3 {
		begun := time.Now()
		res, err := l.nodes[(n+attempt)%len(l.nodes)].TriggerWorkflow(context.Background(), req)
		if err == nil {
			l.mu.Lock()
			l.runs = append(l.runs, &loadRun{kind: kind, id: res.WorkflowID, started: begun})
			l.mu.Unlock()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	l.mu.Lock()
	l.refused++
	l.mu.Unlock()
}

func (l *load) pending() []*loadRun {
	l.mu.Lock()
	defer l.mu.Unlock()
	var open []*loadRun
	for _, r := range l.runs {
		if !isTerminalStatus(r.status) {
			open = append(open, r)
		}
	}
	return open
}

// check asks for the state of each open run, on a copy that answers.
func (l *load) check() {
	var wg sync.WaitGroup
	slots := make(chan struct{}, 16)
	for i, r := range l.pending() {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			for n := range l.nodes {
				status, err := l.nodes[(i+n)%len(l.nodes)].GetWorkflow(context.Background(), r.id)
				var answer *fuse.APIError
				if err != nil && !errors.As(err, &answer) {
					continue // this copy is down
				}
				l.mu.Lock()
				if r.status = "lost"; err == nil {
					r.status = status.Status
				}
				if isTerminalStatus(r.status) {
					r.took = time.Since(r.started)
				}
				l.mu.Unlock()
				return
			}
		})
	}
	wg.Wait()
}

// killInTurns kills one copy after the other and starts it again ten seconds later.
func (l *load) killInTurns(ctx context.Context, every time.Duration, containers []string) {
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		name := containers[i%len(containers)]
		l.t.Logf("%s killing %s", time.Now().Format(time.TimeOnly), name)
		l.docker("kill", name)
		time.Sleep(10 * time.Second)
		l.docker("start", name)
		assert.NoError(l.t, WaitForHealth(l.hc, l.urls[i%len(l.urls)]))
		l.restarts++
	}
}

func (l *load) docker(args ...string) {
	out, err := exec.CommandContext(context.Background(), "docker", args...).CombinedOutput() //nolint:gosec // names from whoever runs the test
	assert.NoError(l.t, err, "docker %v: %s", args, out)
}

// gauge reads one value of /metrics, or 0 when the copy is down.
func (l *load) gauge(base, name string) float64 {
	res, err := l.hc.Get(base + "/metrics") //nolint:noctx // the client has a timeout
	if err != nil {
		return 0
	}
	defer func() { _ = res.Body.Close() }()
	for lines := bufio.NewScanner(res.Body); lines.Scan(); {
		if value, ok := strings.CutPrefix(lines.Text(), name+" "); ok {
			v, _ := strconv.ParseFloat(value, 64)
			return v
		}
	}
	return 0
}

func (l *load) report() {
	parts := make([]string, 0, len(l.urls))
	for _, u := range l.urls {
		parts = append(parts, fmt.Sprintf("%s %.0f MB, %.0f goroutines, %.0f active", strings.TrimPrefix(u, "http://"),
			l.gauge(u, "process_resident_memory_bytes")/1e6, l.gauge(u, "go_goroutines"), l.gauge(u, "fuse_workflows_active")))
	}
	open := len(l.pending())
	l.mu.Lock()
	defer l.mu.Unlock()
	l.t.Logf("%s started %d, open %d | %s", time.Now().Format(time.TimeOnly), len(l.runs), open, strings.Join(parts, " | "))
}

// every calls f at each interval until the context ends.
func every(ctx context.Context, interval time.Duration, f func()) {
	for tick := time.NewTicker(interval); ; {
		select {
		case <-ctx.Done():
			tick.Stop()
			return
		case <-tick.C:
			f()
		}
	}
}

func (l *load) sql(dsn, id, statement string) []any {
	l.t.Helper()
	function := "fuse/pkg/sql/exec"
	if strings.HasPrefix(statement, "SELECT") {
		function = "fuse/pkg/sql/query"
	}
	trace := run(l.t, chain("load-"+id, step{"sql", function, inputs{"driver": "mysql", "dsn": dsn, "sql": statement}}))
	rows, _ := output(l.t, trace, "sql")["rows"].([]any)
	return rows
}

func TestLoad_everyAcceptedWorkflowEndsAsItShould(t *testing.T) {
	dsn, mail := requireEnv(t, "E2E_SQL_DSN"), mailbox{}
	if os.Getenv("E2E_MAIL_URL") != "" {
		mail = requireMail(t)
	}
	duration := loadSetting(t, "E2E_LOAD_DURATION", time.Minute)
	killEvery := loadSetting(t, "E2E_LOAD_KILL_EVERY", 0)
	rate, err := strconv.Atoi(os.Getenv("E2E_LOAD_RATE"))
	if err != nil {
		rate = 5
	}
	l := newLoad(t)
	l.sql(dsn, "drop", "DROP TABLE IF EXISTS "+loadTable)
	l.sql(dsn, "create", "CREATE TABLE "+loadTable+" (run VARCHAR(64) NOT NULL, KEY (run))")
	kinds := loadKinds(dsn, mail)
	mix := make([]*loadKind, 0, 20)
	for _, k := range kinds {
		_, err := l.nodes[0].UpsertSchema(context.Background(), k.schema.ID, k.schema)
		require.NoError(t, err)
		mix = append(mix, slices.Repeat([]*loadKind{k}, k.weight)...)
	}

	ctx, stop := context.WithTimeout(context.Background(), duration)
	defer stop()
	watch, stopWatching := context.WithCancel(context.Background())
	defer stopWatching()
	var background, triggers sync.WaitGroup
	background.Go(func() { every(watch, time.Second, l.check) })
	background.Go(func() { every(watch, loadReport, l.report) })
	if killEvery > 0 {
		containers := strings.Split(requireEnv(t, "E2E_NODE_CONTAINERS"), ",")
		background.Go(func() { l.killInTurns(ctx, killEvery, containers) })
	}
	n := 0
	every(ctx, time.Second/time.Duration(rate), func() {
		kind, id := mix[n%len(mix)], n
		n++
		triggers.Go(func() { l.start(kind, id) })
	})
	triggers.Wait()
	assert.Eventually(t, func() bool { return len(l.pending()) == 0 }, loadDrain, time.Second, "workflows still open")
	stopWatching()
	background.Wait()
	l.report()
	l.atRest()

	l.verify(kinds, dsn)
}

// atRest checks that a copy keeps nothing of the workflows that ended. Go gives memory back at its
// next collection, which comes within two minutes on an idle engine.
func (l *load) atRest() {
	// A workflow that was open before can be on another copy now, because copies were killed.
	assert.Eventually(l.t, func() bool {
		var open float64
		for _, u := range l.urls {
			open += l.gauge(u, "fuse_workflows_active")
		}
		return open <= l.open
	}, restBudget, 5*time.Second, "more than the %.0f workflows from before are active", l.open)
	for i, u := range l.urls {
		assert.Eventually(l.t, func() bool {
			return l.gauge(u, "go_goroutines") > 0 &&
				l.gauge(u, "go_goroutines") < l.idle[i].goroutines+restGoroutines &&
				l.gauge(u, "go_memstats_heap_inuse_bytes") < l.idle[i].heap+restHeap
		}, restBudget, 5*time.Second, "%s does not come to rest", u)
		l.t.Logf("%s at rest: %.0f goroutines, %.0f before the load. Heap %.0f MB, %.0f before", u, l.gauge(u, "go_goroutines"),
			l.idle[i].goroutines, l.gauge(u, "go_memstats_heap_inuse_bytes")/1e6, l.idle[i].heap/1e6)
	}
}

func (l *load) verify(kinds []*loadKind, dsn string) {
	t := l.t
	for _, k := range kinds {
		var took []time.Duration
		other := map[string][]string{}
		for _, r := range l.runs {
			switch {
			case r.kind != k:
			case r.status == k.want:
				took = append(took, r.took)
			default:
				other[r.status] = append(other[r.status], r.id)
			}
		}
		assert.Empty(t, other, "%s workflows that did not end as %q", k.name, k.want)
		if len(took) > 0 {
			slices.Sort(took)
			t.Logf("%-8s %6d ended as expected, half within %s, 95%% within %s, slowest %s", k.name, len(took),
				took[len(took)/2].Round(time.Millisecond), took[len(took)*95/100].Round(time.Millisecond), took[len(took)-1].Round(time.Millisecond))
		}
	}
	assert.Zero(t, l.refused, "triggers that no copy accepted")

	counts, _ := l.sql(dsn, "count", "SELECT COUNT(*) AS written, COUNT(DISTINCT run) AS runs FROM "+loadTable)[0].(map[string]any)
	assert.EqualValues(t, len(l.runs), counts["runs"], "runs that wrote their row")
	repeated := fmt.Sprintf("%v rows from %v runs, after %d kills", counts["written"], counts["runs"], l.restarts)
	t.Log(repeated)
	if l.restarts == 0 {
		// A step that a kill cut off runs again, so rows can only repeat after one.
		assert.Equal(t, counts["runs"], counts["written"], "work done twice: %s", repeated)
	}
}
