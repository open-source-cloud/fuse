//nolint:gosec // a test program: its addresses come from the person who runs it
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
)

// maxObjects ends the load: 500,000 writes to a bucket cost US$ 2.50.
const maxObjects = 500_000

// Kinds of run. Of each 100 runs, 1 carries data that goes to the bucket, 5 sleep and 2 run another workflow.
var kinds = [...]string{"outage-plain", "outage-big", "outage-sleep", "outage-sub"}

func kindOf(i int) string {
	switch n := i % 100; {
	case n == 50:
		return kinds[1]
	case n%20 == 7:
		return kinds[2]
	case n%50 == 33:
		return kinds[3]
	}
	return kinds[0]
}

// step is one step of one run, as the service that it calls saw it.
type step struct {
	calls uint8
	keys  uint8 // different keys
	noKey bool
	key   uint64
}

type run struct {
	steps    [3]step
	accepted bool
	at       int32 // seconds after the start of the load
	inOutage uint8 // steps that began during the current outage
	outage   uint8
}

type event struct {
	at   time.Time
	what string
}

type driver struct {
	key, engine, self string
	db                *sql.DB
	client            *http.Client

	mu       sync.Mutex
	runs     []run
	start    time.Time
	events   []event
	replicas map[string]time.Time // last seen
	victim   string
	down     int
	cutNo    int
	cutFrom  time.Time
	cutTo    time.Time
	outages  int
	outageOn bool
	without  int // runs that began two steps in one outage
	refused  int
	waited   int
	objects  int
	stopWhy  string
	running  atomic.Bool
	stopAll  atomic.Bool
	result   string
	peak     peak
}

func drive() {
	u, key := database()
	db, err := mysql.Open(context.Background(), u.String(), mysql.PoolOptions{MaxOpenConns: 6, MaxIdleConns: 1})
	if err != nil {
		fmt.Println("outage: database:", err)
	}
	d := &driver{key: key, engine: os.Getenv("ENGINE_URL"), self: os.Getenv("DRIVER_URL"), db: db, replicas: map[string]time.Time{}}
	d.client = &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, MaxIdleConnsPerHost: 1000, MaxConnsPerHost: 1000}}
	mux := http.NewServeMux()
	mux.HandleFunc("/s/{step}/{run}", d.sink)
	mux.HandleFunc("/poll", d.guard(d.poll))
	mux.HandleFunc("/exit", d.guard(func(_ http.ResponseWriter, r *http.Request) {
		d.note("a server ended by itself: " + r.FormValue("id") + " " + r.FormValue("why"))
	}))
	mux.HandleFunc("/peak", d.guard(d.beginPeak))
	mux.HandleFunc("/cpu", d.guard(d.cpu))
	mux.HandleFunc("/samples", d.guard(d.samples))
	mux.HandleFunc("/start", d.guard(d.begin))
	mux.HandleFunc("/note", d.guard(func(_ http.ResponseWriter, r *http.Request) { d.note(r.FormValue("what")) }))
	mux.HandleFunc("/stop", d.guard(func(http.ResponseWriter, *http.Request) { d.stopAll.Store(true) }))
	mux.HandleFunc("/report", d.guard(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("peak") != "" {
			_, _ = io.WriteString(w, d.peakReport())
			return
		}
		_, _ = io.WriteString(w, d.report())
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	fmt.Println("outage: driver on port", port)
	panic(http.ListenAndServe(":"+port, mux)) //nolint:gosec // a test program
}

func (d *driver) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Outage-Key") != d.key {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

func (d *driver) note(what string) {
	fmt.Println("outage:", what)
	d.mu.Lock()
	d.events = append(d.events, event{time.Now(), what})
	d.mu.Unlock()
}

// sink answers a step.
func (d *driver) sink(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	n := strings.Index("abc", r.PathValue("step"))
	i, err := strconv.Atoi(r.PathValue("run"))
	h := fnv.New64a()
	k := r.Header.Get("Idempotency-Key")
	_, _ = h.Write([]byte(k))
	d.mu.Lock()
	if err == nil && n >= 0 && i >= 0 && i < len(d.runs) {
		x := &d.runs[i]
		s := &x.steps[n]
		if s.calls < 255 {
			s.calls++
		}
		s.noKey = s.noKey || k == ""
		if s.keys == 0 || s.key != h.Sum64() {
			s.keys++
			s.key = h.Sum64()
		}
		if d.outageOn {
			if x.outage != uint8(d.outages) {
				x.outage, x.inOutage = uint8(d.outages), 0
			}
			if x.inOutage++; x.inOutage == 2 {
				d.without++
			}
		}
	}
	d.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func (d *driver) poll(w http.ResponseWriter, r *http.Request) {
	id := r.FormValue("id")
	d.mu.Lock()
	d.replicas[id] = time.Now()
	var o order
	if d.victim == id {
		o.Kill, o.Down, d.victim = true, d.down, ""
	}
	if d.cutNo > 0 && time.Until(d.cutFrom) > 0 {
		o.Cut, o.InMS, o.ForMS = d.cutNo, int(time.Until(d.cutFrom).Milliseconds()), int(d.cutTo.Sub(d.cutFrom).Milliseconds())
	}
	d.mu.Unlock()
	_ = json.NewEncoder(w).Encode(o)
}

func (d *driver) kill(down int) {
	d.mu.Lock()
	ids := slices.Sorted(maps.Keys(d.replicas))
	ids = slices.DeleteFunc(ids, func(id string) bool { return time.Since(d.replicas[id]) > 10*time.Second })
	if len(ids) == 0 {
		d.mu.Unlock()
		d.note("no replica to kill")
		return
	}
	id := ids[len(d.events)%len(ids)]
	d.victim, d.down = id, down
	d.mu.Unlock()
	d.note(fmt.Sprintf("kill -9 of %s, one of %d replicas, down for %d s", id, len(ids), down))
}

// cut takes the database away from all replicas at the same moment.
func (d *driver) cut(length time.Duration) {
	d.mu.Lock()
	d.cutNo++
	d.cutFrom = time.Now().Add(6 * time.Second)
	d.cutTo = d.cutFrom.Add(length)
	from, to := d.cutFrom, d.cutTo
	d.mu.Unlock()
	d.note(fmt.Sprintf("the database goes away for %s", length))
	go func() {
		time.Sleep(time.Until(from.Add(time.Second)))
		d.outage(true)
		time.Sleep(time.Until(to))
		d.outage(false)
	}()
}

func (d *driver) outage(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if on && !d.outageOn {
		d.outages++
	}
	d.outageOn = on
}

// watch sees a database that is really away, and counts the objects in the bucket.
func (d *driver) watch() {
	var count time.Time
	fails := 0
	for ; d.running.Load(); time.Sleep(time.Second) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		// A ping is not enough: a cloud can have a proxy in front of the database, which answers it.
		var one int
		err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM environments").Scan(&one)
		cancel()
		if err != nil {
			if fails++; fails == 2 {
				d.note("the database does not answer: " + err.Error())
				d.outage(true)
			}
		} else {
			if fails >= 2 {
				d.note(fmt.Sprintf("the database answers again after %d failed checks", fails))
				d.outage(false)
			}
			fails = 0
		}
		if time.Since(count) > 5*time.Minute {
			count = time.Now()
			n, err := bucketObjects()
			if err != nil {
				fmt.Println("outage: bucket:", err)
				continue
			}
			d.mu.Lock()
			d.objects = n
			d.mu.Unlock()
			if n > maxObjects {
				d.stop("the bucket has more objects than the budget allows")
			}
			fmt.Println("outage: " + strings.ReplaceAll(d.report(), "\n", " | "))
		}
	}
}

func bucketObjects() (int, error) {
	if os.Getenv("AWS_BUCKET") == "" {
		return 0, nil
	}
	host := strings.TrimPrefix(strings.TrimPrefix(os.Getenv("AWS_ENDPOINT"), "https://"), "http://")
	c, err := minio.New(host, &minio.Options{
		Creds:  credentials.NewStaticV4(os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"), os.Getenv("AWS_SESSION_TOKEN")),
		Secure: !strings.HasPrefix(os.Getenv("AWS_ENDPOINT"), "http://"), Region: os.Getenv("AWS_DEFAULT_REGION"),
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for o := range c.ListObjects(context.Background(), os.Getenv("AWS_BUCKET"), minio.ListObjectsOptions{Recursive: true}) {
		if o.Err != nil {
			return n, o.Err
		}
		n++
	}
	return n, nil
}

func (d *driver) stop(why string) {
	d.mu.Lock()
	if d.stopWhy == "" {
		d.stopWhy = why
	}
	d.mu.Unlock()
	d.stopAll.Store(true)
}

func (d *driver) call(method, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequest(method, d.engine+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+d.key)
	res, err := d.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close() //nolint:errcheck
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b, nil
}

func (d *driver) saveWorkflows() error {
	type m = map[string]any
	from := func(source, value, to string) m {
		if source == "flow" {
			return m{"source": source, "variable": value, "mapTo": to}
		}
		return m{"source": source, "value": value, "mapTo": to}
	}
	call := func(s string) []m {
		return []m{from("schema", d.self, "host"), from("schema", "POST", "method"), from("flow", "trigger."+s, "path")}
	}
	const request = "fuse/pkg/http/request"
	workflow := func(id string, nodes ...any) m {
		list, edges, before := []m{{"id": "trigger", "function": "fuse/pkg/debug/nil"}}, []m{}, "trigger"
		for i := 0; i < len(nodes); i += 3 {
			name := nodes[i].(string)
			list = append(list, m{"id": name, "function": nodes[i+1]})
			edges = append(edges, m{"id": "e" + name, "from": before, "to": name, "input": nodes[i+2]})
			before = name
		}
		return m{"id": id, "name": id, "nodes": list, "edges": edges}
	}
	for _, w := range []m{
		workflow(kinds[0], "a", request, call("a"), "b", request, call("b"), "c", request, call("c")),
		workflow(kinds[1], "a", request, append(call("a"), from("flow", "trigger.big", "body")), "b", request, call("b"), "c", request, call("c")),
		workflow(kinds[2], "a", request, call("a"), "wait", "system/sleep", []m{from("schema", "15s", "duration")}, "b", request, call("b"), "c", request, call("c")),
		workflow("outage-child", "b", request, call("b")),
		workflow(kinds[3], "a", request, call("a"), "child", "system/subworkflow",
			[]m{from("schema", "outage-child", "schemaId"), from("flow", "trigger.child", "input")}, "c", request, call("c")),
	} {
		b, _ := json.Marshal(w)
		status, answer, err := d.call(http.MethodPut, "/v1/schemas/"+w["id"].(string), b)
		if err != nil || status > 299 {
			return fmt.Errorf("save %s: %d %s %v", w["id"], status, answer, err)
		}
	}
	return nil
}

// begin starts the load, once: rate, secs, kill (seconds between kills) and plan, a list of
// second:action[:seconds] with the actions cut, kill and both.
func (d *driver) begin(w http.ResponseWriter, r *http.Request) {
	rate, _ := strconv.Atoi(r.FormValue("rate"))
	secs, _ := strconv.Atoi(r.FormValue("secs"))
	every, _ := strconv.Atoi(r.FormValue("kill"))
	if rate < 1 || secs < 1 || rate*secs > 2_000_000 || !d.running.CompareAndSwap(false, true) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if err := d.saveWorkflows(); err != nil {
		d.running.Store(false)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, err.Error())
		return
	}
	d.mu.Lock()
	d.runs, d.start, d.result, d.events = make([]run, rate*secs), time.Now(), "", nil
	d.without, d.refused, d.waited, d.stopWhy = 0, 0, 0, ""
	d.mu.Unlock()
	d.stopAll.Store(false)
	end := d.start.Add(time.Duration(secs) * time.Second)
	at := func(s int, do func()) {
		time.AfterFunc(time.Duration(s)*time.Second, func() {
			if d.running.Load() && !d.stopAll.Load() {
				do()
			}
		})
	}
	for s := every; every > 0 && s < secs-60; s += every {
		at(s, func() { d.kill(8) })
	}
	for item := range strings.SplitSeq(r.FormValue("plan"), ",") {
		f := strings.Split(item, ":")
		if len(f) != 3 {
			continue
		}
		s, _ := strconv.Atoi(f[0])
		n, _ := strconv.Atoi(f[2])
		at(s, func() {
			switch f[1] {
			case "kill":
				d.kill(n)
			case "cut":
				d.cut(time.Duration(n) * time.Second)
			case "both":
				d.cut(time.Duration(n) * time.Second)
				time.AfterFunc(time.Duration(n/2+6)*time.Second, func() { d.kill(8) })
			}
		})
	}
	go d.watch()
	go d.load(rate, end, r.FormValue("name"))
	_, _ = fmt.Fprintf(w, "started: %d per second until %s\n", rate, end.UTC().Format(time.TimeOnly))
}

func (d *driver) load(rate int, end time.Time, name string) {
	big := strings.Repeat("0123456789abcdef", 768) // 12 KB: over the limit of a row
	slots := make(chan struct{}, 400)
	tick := time.NewTicker(time.Second / time.Duration(rate))
	defer tick.Stop()
	var wg sync.WaitGroup
	sent := 0
	for ; sent < len(d.runs) && time.Now().Before(end) && !d.stopAll.Load(); sent++ {
		<-tick.C
		select {
		case slots <- struct{}{}:
		default: // the engine takes nothing: wait for it
			d.waited++
			slots <- struct{}{}
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-slots }()
			d.trigger(i, name, big, end.Add(5*time.Minute))
		}(sent)
	}
	wg.Wait()
	d.note(fmt.Sprintf("end of the load, %d runs sent", sent))
	for limit := time.Now().Add(6 * time.Minute); time.Now().Before(limit); time.Sleep(2 * time.Second) {
		if d.missing() == 0 && d.open() == 0 {
			break
		}
	}
	time.Sleep(5 * time.Second)
	res := d.check()
	d.mu.Lock()
	d.result = res
	d.mu.Unlock()
	d.running.Store(false)
	fmt.Println("outage: FINAL " + strings.ReplaceAll(d.report(), "\n", " | "))
	// Nothing calls the engine from here on, so that both environments and the database can sleep.
	d.db.SetMaxIdleConns(0)
}

func (d *driver) trigger(i int, name, big string, until time.Time) {
	n := strconv.Itoa(i)
	kind := kindOf(i)
	in := map[string]any{"a": "/s/a/" + n, "b": "/s/b/" + n, "c": "/s/c/" + n}
	switch kind {
	case kinds[1]:
		in["big"] = map[string]any{"text": big}
	case kinds[3]:
		in["child"] = map[string]any{"b": "/s/b/" + n}
	}
	body, _ := json.Marshal(map[string]any{"schemaId": kind, "idempotencyKey": name + "-" + n, "input": in})
	for time.Now().Before(until) {
		status, answer, err := d.call(http.MethodPost, "/v1/workflows/trigger", body)
		d.mu.Lock()
		if err == nil && status < 300 {
			d.runs[i].accepted, d.runs[i].at = true, int32(time.Since(d.start).Seconds())
			d.mu.Unlock()
			return
		}
		d.refused++
		d.mu.Unlock()
		if err == nil && status >= 400 && status < 500 && status != http.StatusTooManyRequests && status != http.StatusRequestTimeout {
			d.stop(fmt.Sprintf("the engine refuses the load: %d %s", status, answer))
			return
		}
		time.Sleep(2 * time.Second)
	}
}

func (d *driver) missing() (n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.runs {
		if d.runs[i].accepted && d.runs[i].steps[2].calls == 0 {
			n++
		}
	}
	return n
}

func (d *driver) open() (n int) {
	n = -1
	_ = d.db.QueryRow("SELECT COUNT(*) FROM workflows WHERE state IN ('untriggered','running','sleeping') AND created_at >= ?", d.start.Add(-time.Minute).UTC()).Scan(&n)
	return n
}

// check reads the database. The driver knows what it asked for, so the numbers must agree.
func (d *driver) check() string {
	var b strings.Builder
	since := d.start.Add(-10 * time.Second).UTC()
	for _, q := range [][2]string{
		{"runs by workflow and state", "SELECT CONCAT(schema_id,' ',state,' ',COUNT(*)) FROM workflows WHERE created_at >= ? GROUP BY schema_id, state ORDER BY 1"},
		{"ended more than once", "SELECT COUNT(*) FROM (SELECT j.workflow_id FROM journal_entries j JOIN workflows w USING (workflow_id) WHERE w.created_at >= ? AND j.entry_type='state:changed' AND j.state='finished' GROUP BY 1 HAVING COUNT(*)>1) x"},
		{"with a gap in the history", "SELECT COUNT(*) FROM (SELECT j.workflow_id FROM journal_entries j JOIN workflows w USING (workflow_id) WHERE w.created_at >= ? GROUP BY 1 HAVING MAX(j.sequence)<>COUNT(*)) x"},
		{"without history", "SELECT COUNT(*) FROM workflows w WHERE w.created_at >= ? AND NOT EXISTS (SELECT 1 FROM journal_entries j WHERE j.workflow_id=w.workflow_id)"},
		{"size of the tables, MB", "SELECT CAST(ROUND(SUM(data_length+index_length)/1048576) AS CHAR) FROM information_schema.tables WHERE table_schema=DATABASE() AND ? IS NOT NULL"},
	} {
		rows, err := d.db.Query(q[1], since)
		if err != nil {
			fmt.Fprintf(&b, "%s: %v\n", q[0], err)
			continue
		}
		var list []string
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			list = append(list, s)
		}
		_ = rows.Close()
		fmt.Fprintf(&b, "%s: %s\n", q[0], strings.Join(list, ", "))
	}
	if n, err := bucketObjects(); err == nil {
		fmt.Fprintf(&b, "objects in the bucket: %d\n", n)
	}
	return b.String()
}

func (d *driver) report() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var accepted, stepsDone, repeated, most, noKey, twoKeys, missing, notAsked int
	keys := map[uint64]int{}
	byKind := map[string]int{}
	oldest := -1
	for i := range d.runs {
		r := &d.runs[i]
		if r.accepted {
			accepted++
			byKind[kindOf(i)]++
			if r.steps[2].calls == 0 {
				missing++
				if oldest < 0 {
					oldest = int(time.Since(d.start).Seconds()) - int(r.at)
				}
			}
		} else if r.steps[0].calls > 0 {
			notAsked++
		}
		for _, s := range r.steps {
			if s.calls == 0 {
				continue
			}
			stepsDone++
			if s.calls > 1 {
				repeated++
				most = max(most, int(s.calls))
			}
			if s.noKey {
				noKey++
			}
			if s.keys > 1 {
				twoKeys++
			}
			if !s.noKey {
				keys[s.key]++
			}
		}
	}
	var b strings.Builder
	state := "stopped"
	if d.running.Load() {
		state = "running"
	}
	fmt.Fprintf(&b, "%s, %s since the start %s\n", state, time.Since(d.start).Round(time.Second), d.stopWhy)
	fmt.Fprintf(&b, "accepted %d %v, not yet at the last step %d (first one waits for %d s), worked on without an answer to the caller %d\n", accepted, byKind, missing, oldest, notAsked)
	fmt.Fprintf(&b, "steps %d, more than once %d (most %d), without a key %d, with two keys %d, keys used by two steps %d\n", stepsDone, repeated, most, noKey, twoKeys, stepsDone-noKey-len(keys))
	fmt.Fprintf(&b, "outages %d, runs that went on without the database %d; requests sent again %d, times the load waited %d; bucket %d objects; replicas %d\n",
		d.outages, d.without, d.refused, d.waited, d.objects, len(d.replicas))
	b.WriteString(d.result)
	for _, e := range d.events {
		fmt.Fprintf(&b, "%s %s\n", e.at.UTC().Format(time.TimeOnly), e.what)
	}
	return b.String()
}
