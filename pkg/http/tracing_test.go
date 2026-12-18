package http_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	fusehttp "github.com/open-source-cloud/fuse/pkg/http"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const sampledTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

func withTraceContextPropagator(t *testing.T) context.Context {
	t.Helper()
	previous := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previous) })

	ctx := propagation.TraceContext{}.Extract(context.Background(),
		propagation.MapCarrier{"traceparent": sampledTraceparent})
	require.True(t, trace.SpanContextFromContext(ctx).IsValid())
	return ctx
}

func TestClientSendRequest_PropagatesTraceparentFromRequestContext(t *testing.T) {
	// Arrange
	ctx := withTraceContextPropagator(t)
	var received string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	// Act
	_, err := fusehttp.NewClient(server.URL).SendRequest(&fusehttp.Request{Path: "/", Context: ctx})

	// Assert
	require.NoError(t, err)
	assert.Equal(t, sampledTraceparent, received)
}

func TestClientSendRequest_KeepsCallerTraceparentHeader(t *testing.T) {
	// Arrange
	ctx := withTraceContextPropagator(t)
	callerValue := "00-11111111111111111111111111111111-2222222222222222-01"
	var received string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	// Act
	_, err := fusehttp.NewClient(server.URL).SendRequest(&fusehttp.Request{
		Path:    "/",
		Context: ctx,
		Headers: map[string]string{"traceparent": callerValue},
	})

	// Assert
	require.NoError(t, err)
	assert.Equal(t, callerValue, received)
}

func TestClientSendRequest_WithoutTraceContextSendsNoTraceparent(t *testing.T) {
	// Arrange
	withTraceContextPropagator(t)
	received := "unset"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	// Act
	_, err := fusehttp.NewClient(server.URL).SendRequest(&fusehttp.Request{Path: "/"})

	// Assert
	require.NoError(t, err)
	assert.Empty(t, received)
}
