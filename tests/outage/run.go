//nolint:gosec // a test program: its addresses come from the person who runs it
package main

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// run1 runs the server straight on the database, and tells the driver every 5 seconds how much CPU
// and memory the container used.
func run1() {
	_, key := database()
	host, _ := os.Hostname()
	cmd := exec.Command("./app", "server")
	cmd.Env, cmd.Stdout, cmd.Stderr = append(os.Environ(), "API_AUTH_ADMIN_KEY="+key), os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	stopping := false
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick := time.NewTicker(5 * time.Second)
	used, held, at := cpuStat()
	for {
		select {
		case s := <-stop:
			stopping = true
			_ = cmd.Process.Signal(s)
		case err := <-done:
			if !stopping {
				tell(key, "/exit?id="+url.QueryEscape(host)+"&why="+url.QueryEscape(fmt.Sprint(err)))
				os.Exit(1)
			}
			return
		case <-tick.C:
			u, h, t := cpuStat()
			secs := t.Sub(at).Seconds()
			go tell(key, fmt.Sprintf("/cpu?id=%s&used=%.3f&held=%.3f&mem=%d", url.QueryEscape(host), (u-used)/secs, (h-held)/secs, memory()))
			used, held, at = u, h, t
		}
	}
}

// cpuStat returns the seconds of CPU used and the seconds the container was held back.
func cpuStat() (used, held float64, at time.Time) {
	b, _ := os.ReadFile("/sys/fs/cgroup/cpu.stat")
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		n, _ := strconv.ParseFloat(f[1], 64)
		switch f[0] {
		case "usage_usec":
			used = n / 1e6
		case "throttled_usec":
			held = n / 1e6
		}
	}
	return used, held, time.Now()
}

func memory() int {
	b, _ := os.ReadFile("/sys/fs/cgroup/memory.current")
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n >> 20
}
