package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"
)

type options struct {
	urls       string
	workflow   string
	label      string
	waiting    int
	throughput throughputOptions
}

func main() {
	var opts options
	flag.StringVar(&opts.urls, "urls", "http://localhost:9091", "comma separated URLs of the replicas")
	flag.StringVar(&opts.workflow, "workflow", "tests/load/workflows/short.json", "workflow to run")
	flag.StringVar(&opts.label, "label", "", "first column of the result row")
	flag.IntVar(&opts.waiting, "waiting", 0, "open this many workflows at once instead of measuring throughput; the workflow has to sleep")
	flag.IntVar(&opts.throughput.inFlight, "in-flight", 50, "workflows kept open on each replica")
	flag.DurationVar(&opts.throughput.warmup, "warmup", 10*time.Second, "time before the measurement")
	flag.DurationVar(&opts.throughput.measure, "measure", 20*time.Second, "length of each measurement")
	flag.Float64Var(&opts.throughput.pace, "pace", 0.7, "part of the measured throughput used to measure latency, 0 to skip")
	flag.IntVar(&opts.throughput.repeat, "repeat", 3, "times to repeat the measurement; the result is the median")
	flag.Parse()
	if opts.throughput.repeat < 1 {
		opts.throughput.repeat = 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, opts); err != nil {
		fmt.Fprintln(os.Stderr, "load test failed:", err)
		os.Exit(1) //nolint:gocritic // nothing is left to clean up
	}
}

func run(ctx context.Context, opts options) error {
	definition, err := os.ReadFile(opts.workflow)
	if err != nil {
		return err
	}
	var schema struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(definition, &schema); err != nil {
		return fmt.Errorf("%s: %w", opts.workflow, err)
	}
	c, err := newCluster(ctx, strings.Split(opts.urls, ","), schema.ID, definition)
	if err != nil {
		return err
	}
	replicas := len(c.engines)

	if opts.waiting > 0 {
		r, err := c.measureWaiting(ctx, opts.waiting, opts.throughput.measure)
		if err != nil {
			return err
		}
		fmt.Printf("| %s | %d | %d | %.0f s | %.0f MB | %.0f MB | %.2f |\n",
			opts.label, replicas, opts.waiting, r.startSeconds,
			r.memoryBefore/bytesPerMegabyte, r.memoryWaiting/bytesPerMegabyte, r.cpu)
		return nil
	}

	r, err := c.measureThroughput(ctx, opts.throughput)
	if err != nil {
		return err
	}
	fmt.Printf("| %s | %s | %d | %.0f (%.0f to %.0f) | %d ms | %d ms | %.2f | %.0f MB |\n",
		opts.label, schema.ID, replicas,
		percentile(r.perSecond, 0.5), r.perSecond[0], r.perSecond[len(r.perSecond)-1],
		percentile(r.latencies, 0.5).Milliseconds(), percentile(r.latencies, 0.95).Milliseconds(),
		percentile(r.cpu, 0.5), percentile(r.memory, 0.5)/bytesPerMegabyte)
	return nil
}
