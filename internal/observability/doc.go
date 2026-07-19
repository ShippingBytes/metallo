// Package observability is prospectd's self-contained OpenTelemetry setup:
// tracer and meter providers, an OTLP/HTTP trace exporter that only dials
// out when a collector endpoint is configured, and a Prometheus scrape
// handler that is always available (see docs/02-architecture.md §7).
//
// Call Setup once per process to obtain a *Providers, use
// Providers.HTTPMiddleware to wrap the server's http.Handler for automatic
// span creation, use the Providers.Metrics helpers (and RegisterHostsByState
// for the hosts-by-state gauge) to record application metrics, expose
// Providers.MetricsHandler at /metrics, and call Providers.Shutdown during
// graceful shutdown so buffered spans flush.
//
// This package does not import anything from cmd/prospectd or internal/api:
// wiring it into the server is a later, separate change (see the package's
// owning task). It has no dependency on a running OTLP collector — with no
// endpoint configured, Setup works entirely offline and metrics are still
// served from the in-process Prometheus registry.
package observability
