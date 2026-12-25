//go:build e2e && e2e_faults

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// These tests break what Fuse depends on while workflows run, or replace Fuse itself by another
// version, and check what was promised to whoever started those workflows. Every step calls a server
// of the test, the witness, which writes down who called and when. So the checks do not rest on what
// the engine says about itself. They run on the two copies of the rehearsal stack:
//
//	make rehearsal-up faults-test                 the database goes away, on MySQL
//	make rehearsal-up faults-test REHEARSAL_DB=postgres
//	make upgrade-test                             from the release before to fuse-app:test, and back
//
//	E2E_NODE_URLS        the copies, comma separated
//	E2E_DB_CONTAINER     the container of the database
//	E2E_UPGRADE_FROM     image of the version before. The copies run it when the test starts

const (
	faultRate      = 200 * time.Millisecond // one workflow started at each interval
	stepWork       = 300 * time.Millisecond // how long the witness takes to answer
	databaseBudget = time.Minute
	// settleBudget is the lease of a replica (30s), the sweep that finds what it left, and the work itself.
	settleBudget = 2 * time.Minute
)

// call is one request of a step.
type call struct {
	step        string
	begun, done time.Time
}

// witness keeps every call of every run, by the key the run was started with.
type witness struct {
	mu    sync.Mutex
	calls map[string][]*call
}

func (w *witness) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	run, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	c := &call{step: name, begun: time.Now()}
	w.mu.Lock()
	w.calls[run] = append(w.calls[run], c)
	w.mu.Unlock()
	time.Sleep(stepWork)
	w.mu.Lock()
	c.done = time.Now()
	w.mu.Unlock()
	rw.WriteHeader(http.StatusOK)
}

func (w *witness) of(run string) []call {
	w.mu.Lock()
	defer w.mu.Unlock()
	all := make([]call, 0, len(w.calls[run]))
	for _, c := range w.calls[run] {
		all = append(all, *c)
	}
	return all
}

type promisedRun struct {
	key, workflowID string
	kind            *promisedKind
}

type promisedKind struct {
	steps  []string // the calls, in the order they must come
	schema fuse.Schema
}

// promises starts workflows without a pause and remembers what the engine accepted.
type promises struct {
	t       *testing.T
	witness *witness
	nodes   []*fuse.Client
	urls    []string
	kinds   []*promisedKind

	stop     context.CancelFunc
	starting sync.WaitGroup
	mu       sync.Mutex
	runs     []promisedRun
	refused  []string
}

func newPromises(t *testing.T) *promises {
	t.Helper()
	p := &promises{t: t, witness: &witness{calls: map[string][]*call{}}}
	hc := NewHTTPClient()
	for _, url := range strings.Split(requireEnv(t, "E2E_NODE_URLS"), ",") {
		require.NoError(t, WaitForHealth(hc, url))
		p.urls, p.nodes = append(p.urls, url), append(p.nodes, sdkClient(t, hc, url))
	}
	host := fmt.Sprintf("http://%s:%d", requireEnv(t, "E2E_HOST"), hostServer(t, ":0", p.witness))
	calls := func(name string) step {
		return step{name, "fuse/pkg/http/request", inputs{"host": host, "method": "POST", "path": from("start." + name)}}
	}
	p.kinds = []*promisedKind{
		{[]string{"one", "two", "three", "four"}, chain("promise-calls", calls("one"), calls("two"), calls("three"), calls("four"))},
		{[]string{"one", "two"}, chain("promise-pause", calls("one"), step{"rest", "system/sleep", inputs{"duration": "3s"}}, calls("two"))},
	}
	for _, k := range p.kinds {
		_, err := p.nodes[0].UpsertSchema(t.Context(), k.schema.ID, k.schema)
		require.NoError(t, err)
	}
	return p
}

// keepStarting starts workflows until finish is called.
func (p *promises) keepStarting() {
	ctx, stop := context.WithCancel(p.t.Context())
	p.stop = stop
	p.starting.Go(func() {
		for n := 0; ctx.Err() == nil; n++ {
			p.starting.Go(func() { p.start(n) })
			time.Sleep(faultRate)
		}
	})
}

// start asks until a copy accepts the workflow, always with the same idempotency key, as a careful
// caller does.
func (p *promises) start(n int) {
	r := promisedRun{key: uuid.NewString(), kind: p.kinds[n%len(p.kinds)]}
	input := map[string]any{}
	for _, name := range r.kind.steps {
		input[name] = "/" + r.key + "/" + name
	}
	var last error
	for attempt, deadline := 0, time.Now().Add(settleBudget); time.Now().Before(deadline); attempt++ {
		started, err := p.nodes[(n+attempt)%len(p.nodes)].TriggerWorkflow(p.t.Context(),
			fuse.TriggerWorkflowRequest{SchemaID: r.kind.schema.ID, IdempotencyKey: r.key, Input: input})
		if err == nil {
			r.workflowID = started.WorkflowID
			p.mu.Lock()
			p.runs = append(p.runs, r)
			p.mu.Unlock()
			return
		}
		last = err
		time.Sleep(500 * time.Millisecond)
	}
	p.mu.Lock()
	p.refused = append(p.refused, last.Error())
	p.mu.Unlock()
}

// finish stops starting workflows and checks each one that was accepted.
func (p *promises) finish() {
	t := p.t
	t.Helper()
	p.stop()
	p.starting.Wait()
	assert.Empty(t, p.refused, "workflows that no copy accepted")
	require.NotEmpty(t, p.runs)

	statuses := map[string]string{}
	assert.Eventually(t, func() bool {
		for _, r := range p.runs {
			if isTerminalStatus(statuses[r.workflowID]) {
				continue
			}
			if w, err := p.nodes[0].GetWorkflow(t.Context(), r.workflowID); err == nil {
				statuses[r.workflowID] = w.Status
			}
		}
		return !slices.ContainsFunc(p.runs, func(r promisedRun) bool { return !isTerminalStatus(statuses[r.workflowID]) })
	}, settleBudget, time.Second, "workflows still open")

	repeated, wrong := 0, map[string][]string{}
	for _, r := range p.runs {
		if s := statuses[r.workflowID]; s != finished {
			wrong["ended as "+s] = append(wrong["ended as "+s], r.workflowID)
			continue
		}
		calls := p.witness.of(r.key)
		repeated += len(calls) - len(r.kind.steps)
		if problem := outOfOrder(r.kind.steps, calls); problem != "" {
			wrong[problem] = append(wrong[problem], r.workflowID)
		}
		trace, err := p.nodes[0].GetWorkflowTrace(t.Context(), r.workflowID)
		if err != nil {
			wrong["its trace cannot be read"] = append(wrong["its trace cannot be read"], r.workflowID)
			continue
		}
		if last := r.kind.steps[len(r.kind.steps)-1]; len(outputs(trace, last)) != 1 {
			problem := fmt.Sprintf("the last step ended %d times", len(outputs(trace, last)))
			wrong[problem] = append(wrong[problem], r.workflowID)
		}
	}
	assert.Empty(t, wrong, "workflows that did not keep the promise")
	t.Logf("%d workflows accepted, %d calls made again", len(p.runs), repeated)
}

// outOfOrder says which step is missing, or began before the one before it had ended once.
func outOfOrder(steps []string, calls []call) string {
	var before time.Time
	for _, name := range steps {
		i := slices.IndexFunc(calls, func(c call) bool { return c.step == name })
		switch {
		case i < 0:
			return "step " + name + " never ran"
		case calls[i].begun.Before(before):
			return "step " + name + " began too early"
		}
		before = calls[i].done
	}
	return ""
}

// wentOn returns the runs that began more than one step in the period. One is right: its step before
// was stored just before the period. A second one means that the engine went on with a result it had
// not stored.
func (p *promises) wentOn(since, until time.Time) []string {
	p.witness.mu.Lock()
	defer p.witness.mu.Unlock()
	var runs []string
	for run, calls := range p.witness.calls {
		begun := map[string]bool{}
		for _, c := range calls {
			if c.begun.After(since) && c.begun.Before(until) {
				begun[c.step] = true
			}
		}
		if len(begun) > 1 {
			runs = append(runs, run)
		}
	}
	return runs
}

func compose(t *testing.T, env []string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "docker", append([]string{"compose", "--profile", requireEnv(t, "E2E_COMPOSE_PROFILE")}, args...)...) //nolint:gosec // fixed arguments of this file
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "docker compose %v: %s", args, out)
}

// The database is killed, not stopped, as when its machine dies.
func TestFault_databaseAway_noRunIsLostAndNoStepGoesOnUnsaved(t *testing.T) {
	container := requireEnv(t, "E2E_DB_CONTAINER")
	for _, away := range []time.Duration{
		5 * time.Second,
		// Longer than half of HA_LEASE_TIMEOUT, when the engine gives up on a write, and than the
		// lease itself, when no replica owns its runs any more.
		45 * time.Second,
	} {
		t.Run(away.String(), func(t *testing.T) {
			p := newPromises(t)
			p.keepStarting()
			time.Sleep(10 * time.Second)

			docker(t, "kill", container)
			t.Cleanup(func() { docker(t, "start", container) })
			gone := time.Now()
			time.Sleep(away)
			back := time.Now()
			docker(t, "start", container)
			for i, url := range p.urls {
				require.Eventually(t, func() bool {
					_, err := p.nodes[i].ListSchemas(t.Context())
					return err == nil
				}, databaseBudget, time.Second, "%s should answer again, without a restart", url)
			}
			time.Sleep(10 * time.Second)

			p.finish()
			assert.Empty(t, p.wentOn(gone, back), "runs that went on while nothing could be stored")
		})
	}
}

// The copies are replaced one at a time while workflows run, as a rolling deployment does, and then
// put back, as after a deployment that went wrong.
func TestUpgrade_replicasReplacedOneByOne_everyRunEnds(t *testing.T) {
	older := requireEnv(t, "E2E_UPGRADE_FROM")
	const newer = "fuse-app:test"
	images := []string{older, older}
	replaceAll := func(t *testing.T, image string) {
		p := newPromises(t)
		p.keepStarting()
		time.Sleep(5 * time.Second)
		for i := range images {
			images[i] = image
			compose(t, []string{"FUSE_IMAGE_1=" + images[0], "FUSE_IMAGE_2=" + images[1]},
				"up", "-d", "--no-deps", "--wait", "--wait-timeout", "120", fmt.Sprintf("fuse-rehearsal-%d", i+1))
			time.Sleep(10 * time.Second) // both versions work on the same database for a while
		}
		p.finish()
	}

	compose(t, []string{"FUSE_IMAGE_MIGRATE=" + newer}, "run", "--rm", "--no-deps", "fuse-migrate")
	t.Run("to the new version", func(t *testing.T) { replaceAll(t, newer) })
	t.Run("back to the version before", func(t *testing.T) { replaceAll(t, older) })
}
