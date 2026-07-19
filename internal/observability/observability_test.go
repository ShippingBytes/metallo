package observability

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestSetupOffline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")

	p, err := Setup(ctx, Config{ServiceName: "prospectd-test", Version: "v0.0.0-test"})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	if p.TracerProvider == nil {
		t.Fatal("Setup returned nil TracerProvider")
	}
	if p.MeterProvider == nil {
		t.Fatal("Setup returned nil MeterProvider")
	}
	if p.Metrics == nil {
		t.Fatal("Setup returned nil Metrics")
	}

	// A span created against an exporter-less provider must not block or
	// error — proof there is no network I/O happening offline.
	_, span := p.TracerProvider.Tracer("test").Start(ctx, "op")
	span.End()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := p.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown returned error: %v", err)
	}
}

func TestSetupUsesEnvEndpointName(t *testing.T) {
	// resolveOTLPEndpoint should prefer the explicit Config value over the
	// environment variable, and fall back to the environment variable when
	// Config is empty.
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector.example:4318")

	if got := resolveOTLPEndpoint(Config{}); got != "http://collector.example:4318" {
		t.Fatalf("resolveOTLPEndpoint() = %q, want env value", got)
	}
	if got := resolveOTLPEndpoint(Config{OTLPEndpoint: "http://explicit:4318"}); got != "http://explicit:4318" {
		t.Fatalf("resolveOTLPEndpoint() = %q, want explicit config value", got)
	}
}

func TestMetricsHandlerServesPrometheusText(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	p, err := Setup(ctx, Config{ServiceName: "prospectd-test"})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	t.Cleanup(func() {
		_ = p.Shutdown(context.Background())
	})

	p.Metrics.ScansStarted.Add(ctx, 1)
	p.Metrics.ScansCompleted.Add(ctx, 1)
	p.Metrics.ScanDuration.Record(ctx, 1.5)

	if _, err := p.RegisterHostsByState(func() map[string]int {
		return map[string]int{"discovered": 3, "provisioned": 2}
	}); err != nil {
		t.Fatalf("RegisterHostsByState returned error: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	p.MetricsHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rec.Code)
	}

	body := rec.Body.String()
	for _, want := range []string{
		"prospect_scans_started_total",
		"prospect_scans_completed_total",
		"prospect_scan_duration_seconds",
		"prospect_hosts_by_state",
		`state="discovered"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q; body:\n%s", want, body)
		}
	}
}

func TestHTTPMiddlewareCreatesSpans(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
	})

	p := &Providers{TracerProvider: tp}

	handler := p.HTTPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), "test.operation")

	req := httptest.NewRequest(http.MethodGet, "/hosts", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rec.Code)
	}

	spans := exporter.GetSpans()
	if len(spans) == 0 {
		t.Fatal("expected at least one span to be recorded, got none")
	}

	found := false
	for _, s := range spans {
		if strings.Contains(s.Name, "test.operation") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a span named around %q, got spans: %+v", "test.operation", spanNames(spans))
	}
}

func spanNames(spans tracetest.SpanStubs) []string {
	names := make([]string, 0, len(spans))
	for _, s := range spans {
		names = append(names, s.Name)
	}
	return names
}

func TestShutdownClean(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	p, err := Setup(ctx, Config{ServiceName: "prospectd-test"})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}

	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatalf("first Shutdown returned error: %v", err)
	}
}
