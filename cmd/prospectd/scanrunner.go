package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/gianarb/prospect/internal/api"
	"github.com/gianarb/prospect/internal/discovery"
	"github.com/gianarb/prospect/internal/inventory"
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
		if rerr := s.inv.RecordScanFailure(ctx, scanID, err); rerr != nil {
			// The failure could not even be recorded — surface that so the
			// caller's safety net marks the scan failed.
			return rerr
		}
		return nil
	}

	results := discovery.ToScanResults(res)
	if err := s.inv.RecordScanResults(ctx, scanID, results); err != nil {
		return err
	}

	s.logger.Info("scan completed",
		slog.String("scan_id", scanID.String()),
		slog.Int("endpoints", len(res.Endpoints)),
		slog.Int("systems", countScanSystems(res)),
		slog.Int("unreachable", len(res.Unreachable)),
	)
	return nil
}

func countScanSystems(res *discovery.Result) int {
	n := 0
	for _, ep := range res.Endpoints {
		n += len(ep.Systems)
	}
	return n
}
