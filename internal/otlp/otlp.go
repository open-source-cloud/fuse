// Package otlp holds what the trace and the metric exporters share: the transport and the resource
// that names this process.
package otlp

import (
	"context"
	"fmt"
	"os"
	"strings"

	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.30.0"

	"github.com/open-source-cloud/fuse/internal/app/config"
)

// Protocols of OTEL_EXPORTER_OTLP_PROTOCOL.
const (
	ProtocolGRPC = "grpc"
	ProtocolHTTP = "http/protobuf"
)

// UseHTTP reports whether the exporters speak OTLP over HTTP instead of gRPC.
func UseHTTP(cfg config.OtelConfig) (bool, error) {
	switch cfg.Protocol {
	case "", ProtocolGRPC:
		return false, nil
	case ProtocolHTTP:
		return true, nil
	default:
		return false, fmt.Errorf("OTEL_EXPORTER_OTLP_PROTOCOL %q is not supported, use %q or %q", cfg.Protocol, ProtocolGRPC, ProtocolHTTP)
	}
}

// SignalURL is the HTTP address of one signal ("traces", "metrics") under the configured endpoint.
func SignalURL(cfg config.OtelConfig, signal string) string {
	return strings.TrimRight(cfg.Endpoint, "/") + "/v1/" + signal
}

// NewResource describes this process. OTEL_RESOURCE_ATTRIBUTES adds to it, for example
// deployment.environment.name.
func NewResource(ctx context.Context, cfg config.OtelConfig) (*resource.Resource, error) {
	attrs := []resource.Option{
		resource.WithFromEnv(),
		resource.WithAttributes(
			semconv.ServiceName(cfg.ServiceName),
			semconv.ServiceVersion(cfg.ServiceVersion),
		),
	}
	// Two replicas without an instance id would write to the same metric series.
	if host, err := os.Hostname(); err == nil {
		attrs = append(attrs, resource.WithAttributes(semconv.ServiceInstanceID(host)))
	}
	return resource.New(ctx, attrs...)
}
