package metrics_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/metrics"
)

func TestPusher_sendsFuseAndRuntimeMetrics(t *testing.T) {
	var path, body string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		path, body = r.URL.Path, string(raw)
	}))
	defer server.Close()

	cfg := &config.Config{}
	cfg.Otel = config.OtelConfig{
		Enabled: true, Protocol: "http/protobuf", Endpoint: server.URL, ServiceName: "fuse", MetricsExporter: "otlp",
	}
	m := metrics.NewFuseMetrics()
	m.WorkflowsCompleted.Inc()

	pusher, err := metrics.NewPusher(cfg, m)
	require.NoError(t, err)
	require.NoError(t, pusher.Shutdown(context.Background()))

	assert.Equal(t, "/v1/metrics", path)
	assert.Contains(t, body, "fuse_workflows_completed_total")
	assert.Contains(t, body, "go_goroutines")
}

func TestPusher_doesNothingUnlessAsked(t *testing.T) {
	cfg := &config.Config{}
	cfg.Otel = config.OtelConfig{Enabled: true, MetricsExporter: "none"}

	pusher, err := metrics.NewPusher(cfg, metrics.NewFuseMetrics())

	require.NoError(t, err)
	assert.NoError(t, pusher.Shutdown(context.Background()))
}
