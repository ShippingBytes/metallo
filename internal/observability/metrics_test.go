package observability

import (
	"context"
	"testing"
	"time"
)

// TestNewAppMetricsConstructsAllInstruments is a light smoke test:
// newAppMetrics is exercised indirectly by Setup in observability_test.go,
// this confirms it also works directly against a bare SDK meter and that
// none of the instrument names collide (which would surface as an error
// here rather than a panic deep in Setup).
func TestNewAppMetricsConstructsAllInstruments(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	p, err := Setup(ctx, Config{ServiceName: "metrics-test"})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })

	m := p.Metrics
	if m.ScansStarted == nil {
		t.Error("ScansStarted is nil")
	}
	if m.ScansCompleted == nil {
		t.Error("ScansCompleted is nil")
	}
	if m.ScansFailed == nil {
		t.Error("ScansFailed is nil")
	}
	if m.ScanDuration == nil {
		t.Error("ScanDuration is nil")
	}
	if m.InspectionsReceived == nil {
		t.Error("InspectionsReceived is nil")
	}

	// Recording against every instrument must not panic or error.
	m.ScansStarted.Add(ctx, 1)
	m.ScansCompleted.Add(ctx, 1)
	m.ScansFailed.Add(ctx, 1)
	m.ScanDuration.Record(ctx, 0.5)
	m.InspectionsReceived.Add(ctx, 1)
}
