package observability

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// AppMetrics are the application-level instruments docs/02-architecture.md
// §7 calls out by name: scans (started/completed/failed, duration) and
// inspections received. cmd/prospectd's wiring (a later change) calls
// these directly from the scan runner and the inspection handler; this
// package only defines and constructs them so that wiring has something
// ready to call.
type AppMetrics struct {
	// ScansStarted counts every discovery scan handed to the runner.
	ScansStarted metric.Int64Counter
	// ScansCompleted counts scans that reached a successful terminal
	// state.
	ScansCompleted metric.Int64Counter
	// ScansFailed counts scans that reached status "failed".
	ScansFailed metric.Int64Counter
	// ScanDuration records wall-clock scan duration in seconds, from
	// start to terminal state (success or failure).
	ScanDuration metric.Float64Histogram
	// InspectionsReceived counts accepted POST /api/v1/inspections calls
	// (a stored hardware snapshot), one per inspection.
	InspectionsReceived metric.Int64Counter
}

// newAppMetrics constructs every AppMetrics instrument against meter.
func newAppMetrics(meter metric.Meter) (*AppMetrics, error) {
	scansStarted, err := meter.Int64Counter(
		"prospect_scans_started",
		metric.WithDescription("Discovery scans started"),
		metric.WithUnit("{scan}"),
	)
	if err != nil {
		return nil, err
	}

	scansCompleted, err := meter.Int64Counter(
		"prospect_scans_completed",
		metric.WithDescription("Discovery scans that finished successfully"),
		metric.WithUnit("{scan}"),
	)
	if err != nil {
		return nil, err
	}

	scansFailed, err := meter.Int64Counter(
		"prospect_scans_failed",
		metric.WithDescription("Discovery scans that finished with an error"),
		metric.WithUnit("{scan}"),
	)
	if err != nil {
		return nil, err
	}

	scanDuration, err := meter.Float64Histogram(
		"prospect_scan_duration_seconds",
		metric.WithDescription("Discovery scan duration from start to terminal state"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, err
	}

	inspectionsReceived, err := meter.Int64Counter(
		"prospect_inspections_received",
		metric.WithDescription("Accepted hardware-inspection manifests (POST /api/v1/inspections)"),
		metric.WithUnit("{inspection}"),
	)
	if err != nil {
		return nil, err
	}

	return &AppMetrics{
		ScansStarted:        scansStarted,
		ScansCompleted:      scansCompleted,
		ScansFailed:         scansFailed,
		ScanDuration:        scanDuration,
		InspectionsReceived: inspectionsReceived,
	}, nil
}

// RegisterHostsByState wires the "hosts by state" gauge docs/02-architecture.md
// §7 calls out ("metrics (hosts by state...)"): on every collection (e.g.
// every Prometheus scrape) f is called once and its result — a map of
// lifecycle state name to current host count — becomes one
// prospect_hosts_by_state{state="..."} observation per entry. f should be
// cheap (a COUNT...GROUP BY query, not a full table scan) since it runs on
// every scrape.
//
// The returned Registration can be passed to its own Unregister method to
// stop observing (e.g. in tests); callers that register once for the life
// of the process can discard it.
func (p *Providers) RegisterHostsByState(f func() map[string]int) (metric.Registration, error) {
	meter := p.MeterProvider.Meter(p.meterName)

	gauge, err := meter.Int64ObservableGauge(
		"prospect_hosts_by_state",
		metric.WithDescription("Current host count by lifecycle state"),
		metric.WithUnit("{host}"),
	)
	if err != nil {
		return nil, err
	}

	return meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for state, count := range f() {
			o.ObserveInt64(gauge, int64(count), metric.WithAttributes(attribute.String("state", state)))
		}
		return nil
	}, gauge)
}
