package http

import (
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// TracingTransport is an http.RoundTripper that writes the trace context of each request's
// context (traceparent, tracestate, baggage) into its headers, using the global OpenTelemetry
// propagator. Headers the caller already set are kept.
type TracingTransport struct {
	Base http.RoundTripper
}

// NewTracingTransport wraps base (http.DefaultTransport when nil) with trace propagation.
func NewTracingTransport(base http.RoundTripper) *TracingTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	return &TracingTransport{Base: base}
}

// RoundTrip injects the trace context and delegates to the base transport.
func (t *TracingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	carrier := propagation.HeaderCarrier{}
	otel.GetTextMapPropagator().Inject(req.Context(), carrier)

	var clone *http.Request
	for key, values := range carrier {
		if req.Header.Get(key) != "" {
			continue
		}
		if clone == nil {
			// A RoundTripper must not modify the caller's request.
			clone = req.Clone(req.Context())
		}
		clone.Header[key] = values
	}
	if clone != nil {
		req = clone
	}

	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}

// NewTracingClient returns an http.Client that propagates the trace context of each request.
func NewTracingClient() *http.Client {
	return &http.Client{Transport: NewTracingTransport(nil)}
}
