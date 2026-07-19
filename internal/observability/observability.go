package observability

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprometheus "go.opentelemetry.io/otel/exporters/prometheus"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// otlpEndpointEnvVar is the standard OTel SDK environment variable for the
// OTLP exporter endpoint (https://opentelemetry.io/docs/specs/otel/protocol/exporter/).
// Setup falls back to it when Config.OTLPEndpoint is empty.
const otlpEndpointEnvVar = "OTEL_EXPORTER_OTLP_ENDPOINT"

// Config carries the inputs to Setup. Only ServiceName is required; the
// zero value otherwise yields an offline setup (no OTLP export) suitable
// for local dev and tests.
type Config struct {
	// ServiceName identifies this process in traces/metrics resource
	// attributes (e.g. "prospectd"). Required.
	ServiceName string
	// Version is the build version reported in resource attributes
	// (internal/version.Version). Optional.
	Version string
	// OTLPEndpoint is the OTLP/HTTP collector base URL (e.g.
	// "http://localhost:4318"). When empty, Setup checks the standard
	// OTEL_EXPORTER_OTLP_ENDPOINT environment variable; when both are
	// empty, traces are created but never exported over the network — an
	// intentional no-op, not an error, so the binary runs offline.
	OTLPEndpoint string
}

// Providers holds the OTel SDK providers Setup builds plus the
// ready-to-use application metrics instruments. Handlers and background
// workers depend on this struct (not package-level globals) so
// observability stays self-contained and testable.
type Providers struct {
	// TracerProvider is the SDK tracer provider. Use it (or
	// HTTPMiddleware) to create spans.
	TracerProvider *sdktrace.TracerProvider
	// MeterProvider is the SDK meter provider backing Metrics and any
	// additional instruments callers create via MeterProvider.Meter(...).
	MeterProvider *sdkmetric.MeterProvider
	// Metrics are pre-built instruments for scan/inspection activity,
	// ready for the server to record against.
	Metrics *AppMetrics

	registry  *prometheus.Registry
	meterName string
}

// Setup builds the tracer and meter providers described in
// docs/02-architecture.md §7: OTLP/HTTP trace export when an endpoint is
// configured (Config.OTLPEndpoint or OTEL_EXPORTER_OTLP_ENDPOINT), metrics
// always available via a Prometheus registry (Providers.MetricsHandler).
// It performs no network I/O when no OTLP endpoint is configured.
func Setup(ctx context.Context, cfg Config) (*Providers, error) {
	res, err := buildResource(cfg)
	if err != nil {
		return nil, err
	}

	registry := prometheus.NewRegistry()
	promReader, err := otelprometheus.New(otelprometheus.WithRegisterer(registry))
	if err != nil {
		return nil, err
	}
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(promReader),
	)

	tp, err := buildTracerProvider(ctx, cfg, res)
	if err != nil {
		return nil, err
	}

	meterName := cfg.ServiceName
	if meterName == "" {
		meterName = "prospect"
	}

	metrics, err := newAppMetrics(mp.Meter(meterName))
	if err != nil {
		return nil, err
	}

	return &Providers{
		TracerProvider: tp,
		MeterProvider:  mp,
		Metrics:        metrics,
		registry:       registry,
		meterName:      meterName,
	}, nil
}

// buildResource assembles the OTel resource (service.name/version plus SDK
// defaults) shared by traces and metrics.
func buildResource(cfg Config) (*resource.Resource, error) {
	return resource.Merge(
		resource.Default(),
		resource.NewSchemaless(
			semconv.ServiceName(cfg.ServiceName),
			semconv.ServiceVersion(cfg.Version),
		),
	)
}

// resolveOTLPEndpoint returns the configured OTLP endpoint, falling back to
// the standard environment variable, or "" when neither is set.
func resolveOTLPEndpoint(cfg Config) string {
	if cfg.OTLPEndpoint != "" {
		return cfg.OTLPEndpoint
	}
	return os.Getenv(otlpEndpointEnvVar)
}

// buildTracerProvider returns a TracerProvider that exports to an OTLP/HTTP
// collector when an endpoint is configured, or one with no exporter
// attached (spans are created, sampled, and immediately discarded — no
// network I/O) otherwise.
func buildTracerProvider(ctx context.Context, cfg Config, res *resource.Resource) (*sdktrace.TracerProvider, error) {
	endpoint := resolveOTLPEndpoint(cfg)
	if endpoint == "" {
		return sdktrace.NewTracerProvider(sdktrace.WithResource(res)), nil
	}

	opts := []otlptracehttp.Option{}
	if u, err := url.Parse(endpoint); err == nil && u.Scheme != "" && u.Host != "" {
		opts = append(opts, otlptracehttp.WithEndpointURL(endpoint))
	} else {
		// Bare host[:port] with no scheme: treat as plaintext, matching
		// common local-collector usage (e.g. "localhost:4318").
		opts = append(opts, otlptracehttp.WithEndpoint(strings.TrimPrefix(endpoint, "//")), otlptracehttp.WithInsecure())
	}

	exp, err := otlptracehttp.New(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(exp),
	), nil
}

// MetricsHandler returns an http.Handler serving the Prometheus exposition
// format for every metric recorded through p.MeterProvider — mount it at
// /metrics. It is always populated (no OTLP endpoint required).
func (p *Providers) MetricsHandler() http.Handler {
	return promhttp.HandlerFor(p.registry, promhttp.HandlerOpts{})
}

// HTTPMiddleware wraps next with otelhttp instrumentation, creating a
// server span for every request using p.TracerProvider. Spans are named
// "operation METHOD path" (e.g. "prospectd.api GET /api/v1/hosts") so a
// single operation label (e.g. the mount point or binary name) still lets
// individual routes stay distinguishable in a trace backend.
func (p *Providers) HTTPMiddleware(next http.Handler, operation string) http.Handler {
	return otelhttp.NewHandler(next, operation,
		otelhttp.WithTracerProvider(p.TracerProvider),
		otelhttp.WithSpanNameFormatter(func(op string, r *http.Request) string {
			return op + " " + r.Method + " " + r.URL.Path
		}),
	)
}

// Tracer is a convenience for callers that want a named tracer from
// p.TracerProvider without importing the trace package directly.
func (p *Providers) Tracer(name string) oteltrace.Tracer {
	return p.TracerProvider.Tracer(name)
}

// Shutdown flushes and releases the tracer and meter providers. Call it
// once during graceful process shutdown, with a bounded context.
func (p *Providers) Shutdown(ctx context.Context) error {
	var errs []error
	if p.TracerProvider != nil {
		if err := p.TracerProvider.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if p.MeterProvider != nil {
		if err := p.MeterProvider.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
