package metrics

import (
	"context"
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	prombridge "go.opentelemetry.io/contrib/bridges/prometheus"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/otlp"
)

const metricsExporterOTLP = "otlp"

// Pusher sends the metrics of /metrics to an OTLP endpoint on an interval
// (OTEL_METRIC_EXPORT_INTERVAL, one minute by default).
type Pusher struct {
	provider *sdkmetric.MeterProvider
}

// NewPusher starts sending when OTEL_ENABLED is true and OTEL_METRICS_EXPORTER is "otlp".
// Otherwise it returns a Pusher that does nothing.
func NewPusher(cfg *config.Config, fuseMetrics *FuseMetrics) (*Pusher, error) {
	if !cfg.Otel.Enabled || cfg.Otel.MetricsExporter != metricsExporterOTLP {
		return &Pusher{}, nil
	}

	ctx := context.Background()
	exporter, err := newMetricExporter(ctx, cfg.Otel)
	if err != nil {
		return nil, fmt.Errorf("metrics: create OTLP exporter: %w", err)
	}
	res, err := otlp.NewResource(ctx, cfg.Otel)
	if err != nil {
		return nil, fmt.Errorf("metrics: create resource: %w", err)
	}

	producer := prombridge.NewMetricProducer(
		prombridge.WithGatherer(prometheus.Gatherers{fuseMetrics.Registry(), NewRuntimeRegistry()}),
	)
	reader := sdkmetric.NewPeriodicReader(exporter, sdkmetric.WithProducer(producer))
	return &Pusher{provider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithResource(res))}, nil
}

// Shutdown sends what is left and stops. Safe to call when nothing is being sent.
func (p *Pusher) Shutdown(ctx context.Context) error {
	if p.provider == nil {
		return nil
	}
	return p.provider.Shutdown(ctx)
}

// NewRuntimeRegistry returns a registry with the metrics of the Go runtime and of the process.
func NewRuntimeRegistry() *prometheus.Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return reg
}

func newMetricExporter(ctx context.Context, cfg config.OtelConfig) (sdkmetric.Exporter, error) {
	useHTTP, err := otlp.UseHTTP(cfg)
	if err != nil {
		return nil, err
	}
	if useHTTP {
		// Headers come from OTEL_EXPORTER_OTLP_HEADERS, read by the exporter itself.
		return otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(otlp.SignalURL(cfg, "metrics")))
	}
	opts := []otlpmetricgrpc.Option{otlpmetricgrpc.WithEndpoint(cfg.Endpoint)}
	if cfg.Insecure {
		opts = append(opts, otlpmetricgrpc.WithInsecure())
	}
	return otlpmetricgrpc.New(ctx, opts...)
}
