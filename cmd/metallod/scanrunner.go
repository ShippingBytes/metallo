package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/shippingbytes/metallo/internal/api"
	"github.com/shippingbytes/metallo/internal/discovery"
	"github.com/shippingbytes/metallo/internal/inventory"
	"github.com/shippingbytes/metallo/internal/observability"
)

// scanRunner implements api.ScanRunner by wiring the discovery scanner to the
// inventory service: it runs discovery.Scan, adapts the result into the
// neutral inventory.ScanResults shape, and records hosts + scan status. This
// is the composition seam the architecture keeps deliberately thin — the api
// package never imports discovery, and inventory never imports discovery;
// this file is where the three meet (docs/02-architecture.md §1/§2).
type scanRunner struct {
	inv     *inventory.Service
	logger  *slog.Logger
	timeout time.Duration
	// metrics records scan activity (docs/02-architecture.md §7). Optional —
	// tests and any future caller that doesn't wire observability leave it
	// nil, and Run skips recording rather than panicking.
	metrics *observability.AppMetrics
}

// Run executes one scan. Credentials are passed through in memory only and
// never logged (docs/02-architecture.md §6). On a discovery failure it
// records the scan as failed via inventory and returns nil, since the failure
// is already persisted; it returns a non-error only for genuine plumbing
// faults the caller should surface.
func (s *scanRunner) Run(ctx context.Context, scanID uuid.UUID, targets []string, creds []api.Credential) error {
	dcreds := make([]discovery.Credential, 0, len(creds))
	for _, c := range creds {
		dcreds = append(dcreds, discovery.Credential{Username: c.Username, Password: c.Password})
	}

	s.logger.Info("scan started",
		slog.String("scan_id", scanID.String()),
		slog.Int("targets", len(targets)),
		slog.Int("credentials", len(dcreds)),
	)
	start := time.Now()
	if s.metrics != nil {
		s.metrics.ScansStarted.Add(ctx, 1)
	}

	res, err := discovery.Scan(ctx, discovery.Config{
		Targets:     targets,
		Credentials: dcreds,
		Timeout:     s.timeout,
	})
	if err != nil {
		s.logger.Error("scan failed",
			slog.String("scan_id", scanID.String()),
			slog.String("error", err.Error()),
		)
		s.recordTerminal(ctx, "failed", start)
		if rerr := s.inv.RecordScanFailure(ctx, scanID, err); rerr != nil {
			// The failure could not even be recorded — surface that so the
			// caller's safety net marks the scan failed.
			return rerr
		}
		return nil
	}

	results := discovery.ToScanResults(res)
	if err := s.inv.RecordScanResults(ctx, scanID, results); err != nil {
		s.recordTerminal(ctx, "failed", start)
		return err
	}

	// "completed" matches the store's terminal scan status string
	// (store.FinishScanParams / api's scan JSON) so metallo_scans_completed
	// and the persisted scan row agree on what success is called.
	s.recordTerminal(ctx, "completed", start)
	s.logger.Info("scan completed",
		slog.String("scan_id", scanID.String()),
		slog.Int("endpoints", len(res.Endpoints)),
		slog.Int("systems", countScanSystems(res)),
		slog.Int("unreachable", len(res.Unreachable)),
	)
	return nil
}

// recordTerminal records the scan/failed counter and scan duration histogram
// for a scan's terminal state. A no-op when metrics aren't wired (e.g. in
// tests that construct scanRunner directly).
func (s *scanRunner) recordTerminal(ctx context.Context, status string, start time.Time) {
	if s.metrics == nil {
		return
	}
	switch status {
	case "completed":
		s.metrics.ScansCompleted.Add(ctx, 1)
	case "failed":
		s.metrics.ScansFailed.Add(ctx, 1)
	}
	s.metrics.ScanDuration.Record(ctx, time.Since(start).Seconds(),
		metric.WithAttributes(attribute.String("status", status)))
}

func countScanSystems(res *discovery.Result) int {
	n := 0
	for _, ep := range res.Endpoints {
		n += len(ep.Systems)
	}
	return n
}
