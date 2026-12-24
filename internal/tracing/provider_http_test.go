package tracing_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"

	"github.com/open-source-cloud/fuse/internal/tracing"
)

func TestNewProvider_httpSendsToTheTracesPathWithTheKey(t *testing.T) {
	previousProvider, previousPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
	})

	got := make(chan *http.Request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got <- r }))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Basic%20abc")

	cfg := noopConfig()
	cfg.Otel.Enabled = true
	cfg.Otel.Protocol = "http/protobuf"
	cfg.Otel.Endpoint = server.URL + "/otlp"
	p, err := tracing.NewProvider(cfg)
	require.NoError(t, err)

	_, span := p.StartSpan(context.Background(), "test")
	span.End()
	require.NoError(t, p.Shutdown(context.Background()))

	require.Len(t, got, 1)
	r := <-got
	assert.Equal(t, "/otlp/v1/traces", r.URL.Path)
	assert.Equal(t, "Basic abc", r.Header.Get("Authorization"))
}

func TestNewProvider_unknownProtocolFails(t *testing.T) {
	cfg := noopConfig()
	cfg.Otel.Enabled = true
	cfg.Otel.Protocol = "http/json"

	_, err := tracing.NewProvider(cfg)

	assert.ErrorContains(t, err, "OTEL_EXPORTER_OTLP_PROTOCOL")
}
