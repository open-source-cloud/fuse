//nolint:gosec // a test program: its addresses come from the person who runs it
package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// maxFlight is how many requests wait for an answer at most. Over it a run is not sent, and counted.
const maxFlight = 3000

// part is a piece of the load: the rate goes in a straight line from one value to the other.
type part struct {
	name     string
	secs     int
	from, to float64
}

type usage struct {
	at         time.Time
	used, held float64
	mem        int
}

// sample is what was seen in 5 seconds.
type sample struct {
	at                              time.Time
	part                            int
	sent, accepted, refused, unsent int64
	open                            int
	replicas                        int
	cpu, cpuMax, held, own          float64
	mem                             int
}

type peak struct {
	parts    []part
	now      atomic.Int32
	ids      [][16]byte // accepted
	answers  [][]int32  // ms, of the requests of each part
	ends     [][]int32  // ms from the request to the stored end, of the runs followed
	late     []int
	why      map[string]int
	list     []sample
	use      map[string]usage
	sent     atomic.Int64
	refused  atomic.Int64
	unsent   atomic.Int64
	flight   atomic.Int64
	accepted atomic.Int64
	limit    int64
	begun    time.Time
	checked  string
}

func (d *driver) cpu(_ http.ResponseWriter, r *http.Request) {
	used, _ := strconv.ParseFloat(r.FormValue("used"), 64)
	held, _ := strconv.ParseFloat(r.FormValue("held"), 64)
	mem, _ := strconv.Atoi(r.FormValue("mem"))
	d.mu.Lock()
	if d.peak.use == nil {
		d.peak.use = map[string]usage{}
	}
	d.peak.use[r.FormValue("id")] = usage{time.Now(), used, held, mem}
	d.mu.Unlock()
}

// beginPeak starts a load: parts is a list of name:seconds:from:to, and max ends it after that many runs.
func (d *driver) beginPeak(w http.ResponseWriter, r *http.Request) {
	var parts []part
	total := 0.0
	for item := range strings.SplitSeq(r.FormValue("parts"), ",") {
		f := strings.Split(item, ":")
		if len(f) != 4 {
			http.Error(w, "a part is name:seconds:from:to, not "+item, http.StatusBadRequest)
			return
		}
		secs, _ := strconv.Atoi(f[1])
		from, _ := strconv.ParseFloat(f[2], 64)
		to, _ := strconv.ParseFloat(f[3], 64)
		parts = append(parts, part{f[0], secs, from, to})
		total += float64(secs) * (from + to) / 2
	}
	limit, _ := strconv.ParseInt(r.FormValue("max"), 10, 64)
	if limit <= 0 || !d.running.CompareAndSwap(false, true) {
		http.Error(w, "max is missing, or a load runs", http.StatusConflict)
		return
	}
	definition, err := os.ReadFile("tests/load/workflows/short.json")
	if err == nil {
		var status int
		var answer []byte
		status, answer, err = d.call(http.MethodPut, "/v1/schemas/load-short", definition)
		if err == nil && status > 299 {
			err = fmt.Errorf("%d %s", status, answer)
		}
	}
	if err != nil {
		d.running.Store(false)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	d.stopAll.Store(false)
	d.mu.Lock()
	use := d.peak.use
	d.peak = peak{parts: parts, answers: make([][]int32, len(parts)), ends: make([][]int32, len(parts)), late: make([]int, len(parts)), //nolint:govet // no load runs
		why: map[string]int{}, use: use, limit: limit, begun: time.Now(), ids: make([][16]byte, 0, int(min(total, float64(limit))))}
	d.events, d.stopWhy = nil, ""
	d.mu.Unlock()
	go d.runPeak()
	_, _ = fmt.Fprintf(w, "started: %.0f runs in %d parts\n", total, len(parts))
}

func (d *driver) runPeak() {
	p := &d.peak
	watching := make(chan struct{})
	go d.watchPeak(watching)
	var wg sync.WaitGroup
	for i, x := range p.parts {
		p.now.Store(int32(i))
		start, sent := time.Now(), 0
		for !d.stopAll.Load() {
			t := time.Since(start).Seconds()
			if t >= float64(x.secs) {
				break
			}
			due := int(x.from*t + (x.to-x.from)*t*t/2/float64(x.secs))
			every := max(1, int((x.from+x.to)/2/2)) // follow about two runs per second
			for ; sent < due; sent++ {
				if p.flight.Load() >= maxFlight {
					p.unsent.Add(1)
					continue
				}
				p.flight.Add(1)
				p.sent.Add(1)
				follow := sent%every == 0
				wg.Go(func() { d.one(i, follow) })
			}
			if p.accepted.Load() >= p.limit {
				d.stop("the limit of runs was reached")
			}
			time.Sleep(4 * time.Millisecond)
		}
	}
	d.note("end of the load")
	wg.Wait()
	for limit := time.Now().Add(15 * time.Minute); time.Now().Before(limit) && d.openShort() != 0; {
		time.Sleep(3 * time.Second)
	}
	d.note(fmt.Sprintf("nothing is left to do, or 15 minutes are over: %d open", d.openShort()))
	close(watching)
	res := d.checkPeak()
	d.mu.Lock()
	p.checked = res
	d.mu.Unlock()
	d.running.Store(false)
	fmt.Println("outage: FINAL " + strings.ReplaceAll(d.peakReport(), "\n", " | "))
	d.db.SetMaxIdleConns(0)
}

func (d *driver) one(i int, follow bool) {
	p := &d.peak
	start := time.Now()
	status, answer, err := d.call(http.MethodPost, "/v1/workflows/trigger", []byte(`{"schemaID":"load-short"}`))
	p.flight.Add(-1)
	took := int32(time.Since(start).Milliseconds())
	var a struct {
		ID string `json:"workflowId"`
	}
	var id [16]byte
	if err == nil && status == http.StatusOK {
		_ = json.Unmarshal(answer, &a)
		if n, e := hex.Decode(id[:], []byte(strings.ReplaceAll(a.ID, "-", ""))); e != nil || n != 16 {
			err = fmt.Errorf("the answer has no id")
		}
	}
	d.mu.Lock()
	p.answers[i] = append(p.answers[i], took)
	if err != nil || status != http.StatusOK {
		why := strconv.Itoa(status) + " " + string(answer[:min(len(answer), 90)])
		if err != nil {
			why = err.Error()
			why = why[max(0, len(why)-60):]
		}
		p.why[why]++
		d.mu.Unlock()
		p.refused.Add(1)
		return
	}
	p.ids = append(p.ids, id)
	d.mu.Unlock()
	p.accepted.Add(1)
	if !follow {
		return
	}
	for age := time.Duration(0); age < 2*time.Minute; age = time.Since(start) {
		time.Sleep(max(50*time.Millisecond, age/10))
		status, answer, err := d.call(http.MethodGet, "/v1/workflows/"+a.ID, nil)
		if err == nil && status == http.StatusOK && bytes.Contains(answer, []byte(`"status":"finished"`)) {
			d.mu.Lock()
			p.ends[i] = append(p.ends[i], int32(time.Since(start).Milliseconds()))
			d.mu.Unlock()
			return
		}
	}
	d.mu.Lock()
	p.late[i]++
	d.mu.Unlock()
}

func (d *driver) openShort() (n int) {
	n = -1
	_ = d.db.QueryRow("SELECT COUNT(*) FROM workflows WHERE state IN ('untriggered','running','sleeping')").Scan(&n)
	return n
}

func (d *driver) watchPeak(end chan struct{}) {
	p := &d.peak
	used, _, at := cpuStat()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for n := 0; ; n++ {
		select {
		case <-end:
			return
		case <-tick.C:
		}
		s := sample{part: int(p.now.Load()), open: d.openShort()}
		s.at, s.sent, s.accepted, s.refused, s.unsent = time.Now(), p.sent.Load(), p.accepted.Load(), p.refused.Load(), p.unsent.Load()
		u, _, t := cpuStat()
		s.own = (u - used) / t.Sub(at).Seconds()
		used, at = u, t
		d.mu.Lock()
		for id, x := range p.use {
			if time.Since(x.at) > 12*time.Second {
				delete(p.use, id)
				continue
			}
			s.replicas++
			s.cpu += x.used
			s.held += x.held
			s.cpuMax, s.mem = max(s.cpuMax, x.used), max(s.mem, x.mem)
		}
		if s.replicas > 0 {
			s.cpu /= float64(s.replicas)
			s.held /= float64(s.replicas)
		}
		p.list = append(p.list, s)
		d.mu.Unlock()
		if n%12 == 0 {
			fmt.Println("outage: sample", s.line(p.parts))
		}
	}
}

func (s sample) line(parts []part) string {
	return fmt.Sprintf("%s\t%s\tsent %d\taccepted %d\trefused %d\tunsent %d\topen %d\treplicas %d\tcpu %.2f\tcpumax %.2f\theld %.2f\tmem %d\town %.2f",
		s.at.UTC().Format(time.TimeOnly), parts[s.part].name, s.sent, s.accepted, s.refused, s.unsent, s.open, s.replicas, s.cpu, s.cpuMax, s.held, s.mem, s.own)
}

// samples answers the samples from number n on.
func (d *driver) samples(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.FormValue("n"))
	d.mu.Lock()
	list, parts := d.peak.list[min(n, len(d.peak.list)):], d.peak.parts
	d.mu.Unlock()
	for _, s := range list {
		_, _ = io.WriteString(w, s.line(parts)+"\n")
	}
}

func quantiles(v []int32) string {
	if len(v) == 0 {
		return "-"
	}
	v = slices.Sorted(slices.Values(v))
	at := func(q float64) int32 { return v[int(float64(len(v)-1)*q)] }
	return fmt.Sprintf("%d/%d/%d", at(.5), at(.95), v[len(v)-1])
}

func (d *driver) peakReport() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := &d.peak
	var b strings.Builder
	fmt.Fprintf(&b, "running %v, %s since the start, sent %d, accepted %d, refused %d %v, not sent %d %s\n",
		d.running.Load(), time.Since(p.begun).Round(time.Second), p.sent.Load(), p.accepted.Load(), p.refused.Load(), p.why, p.unsent.Load(), d.stopWhy)
	b.WriteString("part\twanted/s\taccepted/s\tended/s\topen at the end\tmost open\treplicas\tcpu\theld\tmem\town cpu\tanswer ms 50/95/max\tend ms 50/95/max\tlate\n")
	var before sample
	for i, x := range p.parts {
		var in []sample
		for _, s := range p.list {
			if s.part == i {
				in = append(in, s)
			}
		}
		if len(in) == 0 {
			continue
		}
		// The samples after the last part are the engine catching up.
		in = in[:min(len(in), max(1, x.secs/5))]
		if before.at.IsZero() {
			before.at = p.begun
		}
		last := in[len(in)-1]
		secs := last.at.Sub(before.at).Seconds()
		var cpu, held, own float64
		most, mem, low, high := 0, 0, 99, 0
		for _, s := range in {
			cpu, held, own = cpu+s.cpu, held+s.held, max(own, s.own)
			most, mem, low, high = max(most, s.open), max(mem, s.mem), min(low, s.replicas), max(high, s.replicas)
		}
		n := float64(len(in))
		fmt.Fprintf(&b, "%s\t%.0f-%.0f\t%.1f\t%.1f\t%d\t%d\t%d-%d\t%.2f\t%.2f\t%d\t%.2f\t%s\t%s\t%d\n", x.name, x.from, x.to,
			float64(last.accepted-before.accepted)/secs, float64(last.accepted-before.accepted-int64(last.open-before.open))/secs,
			last.open, most, low, high, cpu/n, held/n, mem, own, quantiles(p.answers[i]), quantiles(p.ends[i]), p.late[i])
		before = last
	}
	b.WriteString(p.checked)
	for _, e := range d.events {
		fmt.Fprintf(&b, "%s %s\n", e.at.UTC().Format(time.TimeOnly), e.what)
	}
	return b.String()
}

// checkPeak compares the runs that were accepted with the ones in the database, and looks into the
// history of each, 20 seconds of the load at a time.
func (d *driver) checkPeak() string {
	p := &d.peak
	d.mu.Lock()
	ids := slices.Clone(p.ids)
	d.mu.Unlock()
	slices.SortFunc(ids, func(a, b [16]byte) int { return bytes.Compare(a[:], b[:]) })
	seen := make([]bool, len(ids))
	var mu sync.Mutex
	states, odd, faults := map[string]int{}, map[string]int{}, []string{}
	extra, inDB := 0, 0
	failed := func(err error) { mu.Lock(); faults = append(faults, err.Error()); mu.Unlock() }
	windows := make(chan time.Time)
	var wg sync.WaitGroup
	const width = 20 * time.Second
	for range 4 {
		wg.Go(func() {
			for from := range windows {
				rows, err := d.db.Query("SELECT workflow_id, state FROM workflows WHERE schema_id='load-short' AND created_at >= ? AND created_at < ?", from, from.Add(width))
				if err != nil {
					failed(err)
					continue
				}
				for rows.Next() {
					var id, state string
					_ = rows.Scan(&id, &state)
					var k [16]byte
					_, _ = hex.Decode(k[:], []byte(strings.ReplaceAll(id, "-", "")))
					i, ok := slices.BinarySearchFunc(ids, k, func(a, b [16]byte) int { return bytes.Compare(a[:], b[:]) })
					mu.Lock()
					inDB++
					states[state]++
					if ok {
						seen[i] = true
					} else {
						extra++
					}
					mu.Unlock()
				}
				if err := rows.Err(); err != nil {
					failed(err)
				}
				_ = rows.Close()
				rows, err = d.db.Query(`SELECT CONCAT('steps ',steps,', ends ',ends,', gap ',gap), COUNT(*) FROM (
					SELECT SUM(j.entry_type='step:completed') steps, SUM(j.entry_type='state:changed' AND j.state='finished') ends, COALESCE(MAX(j.sequence)<>COUNT(*),1) gap
					FROM workflows w LEFT JOIN journal_entries j ON j.workflow_id=w.workflow_id
					WHERE w.schema_id='load-short' AND w.created_at >= ? AND w.created_at < ? GROUP BY w.workflow_id) x GROUP BY 1`, from, from.Add(width))
				if err != nil {
					failed(err)
					continue
				}
				for rows.Next() {
					var what string
					var n int
					_ = rows.Scan(&what, &n)
					mu.Lock()
					odd[what] += n
					mu.Unlock()
				}
				if err := rows.Err(); err != nil {
					failed(err)
				}
				_ = rows.Close()
			}
		})
	}
	for t := p.begun.Add(-20 * time.Second).UTC(); t.Before(time.Now()); t = t.Add(width) {
		windows <- t
	}
	close(windows)
	wg.Wait()
	lost := 0
	for _, ok := range seen {
		if !ok {
			lost++
		}
	}
	return fmt.Sprintf("in the database %d %v; accepted and not there %d; there and not accepted %d\nhistory: %v\nchecks that failed: %d %v\n",
		inDB, states, lost, extra, odd, len(faults), faults[:min(len(faults), 3)])
}
