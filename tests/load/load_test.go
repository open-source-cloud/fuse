package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const metricsText = `# HELP fuse_workflows_active Number of workflows.
fuse_workflows_active %d
fuse_workflows_completed_total %d
fuse_workflows_failed_total 0
process_cpu_seconds_total 1.5
process_resident_memory_bytes 1.048576e+06
`

// fakeEngine ends every workflow at once, and reports the given status for all of them.
func fakeEngine(t *testing.T, status string) string {
	t.Helper()
	var finished atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/schemas/{id}", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("POST /v1/workflows/trigger", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"workflowId":"wf-%d"}`, finished.Add(1))
	})
	mux.HandleFunc("GET /v1/workflows/{id}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"status":%q}`, status)
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, metricsText, 0, finished.Load())
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

func TestParseUsage(t *testing.T) {
	t.Run("reads the metrics it needs", func(t *testing.T) {
		got, err := parseUsage(fmt.Appendf(nil, metricsText, 3, 7))

		require.NoError(t, err)
		assert.Equal(t, usage{finished: 7, active: 3, cpuSeconds: 1.5, memory: bytesPerMegabyte}, got)
	})
	t.Run("fails when a metric is missing", func(t *testing.T) {
		_, err := parseUsage([]byte("fuse_workflows_active 1\n"))

		assert.ErrorContains(t, err, "found 1 of 5 metrics")
	})
}

func TestPercentile(t *testing.T) {
	sorted := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}

	assert.InDelta(t, 5, percentile(sorted, 0.5), 0)
	assert.InDelta(t, 10, percentile(sorted, 0.95), 0)
	assert.InDelta(t, 2, percentile([]float64{1, 2, 3}, 0.5), 0)
	assert.Zero(t, percentile([]float64{}, 0.5))
}

func TestMeasureThroughput(t *testing.T) {
	opts := throughputOptions{inFlight: 2, measure: 300 * time.Millisecond, pace: 0.5, repeat: 2}

	t.Run("counts the workflows of all replicas", func(t *testing.T) {
		urls := []string{fakeEngine(t, statusFinished), fakeEngine(t, statusFinished)}
		c, err := newCluster(context.Background(), urls, "load", []byte("{}"))
		require.NoError(t, err)

		got, err := c.measureThroughput(context.Background(), opts)

		require.NoError(t, err)
		assert.Len(t, got.perSecond, 2)
		assert.Positive(t, got.perSecond[0])
		assert.NotEmpty(t, got.latencies)
	})
	t.Run("fails when a workflow is not stored as finished", func(t *testing.T) {
		c, err := newCluster(context.Background(), []string{fakeEngine(t, "running")}, "load", []byte("{}"))
		require.NoError(t, err)
		noLatency := opts
		noLatency.pace = 0

		_, err = c.measureThroughput(context.Background(), noLatency)

		require.Error(t, err)
		assert.True(t, strings.HasSuffix(err.Error(), "workflows are not finished"), err.Error())
	})
}
