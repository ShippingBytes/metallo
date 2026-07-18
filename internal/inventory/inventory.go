package inventory

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/gianarb/prospect/internal/store"
)

// hostStore is the subset of *store.Store inventory needs, so tests can
// substitute a fake without touching Postgres.
type hostStore interface {
	UpsertHost(ctx context.Context, p store.UpsertHostParams) (store.Host, error)
	FinishScan(ctx context.Context, p store.FinishScanParams) (store.Scan, error)
}

// Service is the thin layer over store that turns a scan's raw findings
// into Host rows and a finished Scan row. It intentionally does not import
// internal/discovery (see docs/02-architecture.md §2/§3): discovery adapts
// its own results into the neutral ScanResult shape defined here, keeping
// the dependency arrow one-directional.
type Service struct {
	store hostStore
}

// New builds a Service over the given store.
func New(st hostStore) *Service {
	return &Service{store: st}
}

// SystemResult is one Redfish System found at an endpoint during a scan —
// vendor-neutral facts as reported, not yet interpreted.
type SystemResult struct {
	// SystemID is the Redfish System's Id (or equivalent stable identifier),
	// used together with Endpoint as the host's natural key.
	SystemID    string
	Vendor      string
	Model       string
	Serial      string
	PowerState  string
	Health      string
	BMCFirmware string
	// Raw is the full raw Redfish System document (or as much of it as the
	// caller wants preserved), stored verbatim in hosts.raw.
	Raw json.RawMessage
}

// EndpointResult is everything discovered at one BMC endpoint: its Redfish
// ServiceRoot version and every System found underneath it (BMCs may expose
// more than one System, e.g. blade chassis).
type EndpointResult struct {
	Endpoint       string
	RedfishVersion string
	Systems        []SystemResult
}

// ScanResults is the full neutral result set for one scan run.
type ScanResults []EndpointResult

// RecordScanResults upserts a Host row for every System found across
// results, then marks the scan finished with status "completed" and the
// resulting endpoint/system counts. It is the only write path from a scan
// run into the hosts table.
func (s *Service) RecordScanResults(ctx context.Context, scanID uuid.UUID, results ScanResults) error {
	systemCount := 0
	for _, ep := range results {
		for _, sys := range ep.Systems {
			p := store.UpsertHostParams{
				Endpoint:       ep.Endpoint,
				SystemID:       sys.SystemID,
				RedfishVersion: strPtr(ep.RedfishVersion),
				Vendor:         strPtr(sys.Vendor),
				Model:          strPtr(sys.Model),
				Serial:         strPtr(sys.Serial),
				PowerState:     strPtr(sys.PowerState),
				Health:         strPtr(sys.Health),
				BMCFirmware:    strPtr(sys.BMCFirmware),
				Raw:            sys.Raw,
			}
			if _, err := s.store.UpsertHost(ctx, p); err != nil {
				return fmt.Errorf("recording host %s/%s: %w", ep.Endpoint, sys.SystemID, err)
			}
			systemCount++
		}
	}

	if _, err := s.store.FinishScan(ctx, store.FinishScanParams{
		ID:             scanID,
		Status:         "completed",
		FoundEndpoints: len(results),
		FoundSystems:   systemCount,
	}); err != nil {
		return fmt.Errorf("finishing scan %s: %w", scanID, err)
	}
	return nil
}

// RecordScanFailure marks a scan as failed with the given error, e.g. when
// the ScanRunner errors before (or instead of) producing any results.
func (s *Service) RecordScanFailure(ctx context.Context, scanID uuid.UUID, scanErr error) error {
	msg := scanErr.Error()
	if _, err := s.store.FinishScan(ctx, store.FinishScanParams{
		ID:     scanID,
		Status: "failed",
		Error:  &msg,
	}); err != nil {
		return fmt.Errorf("recording scan %s failure: %w", scanID, err)
	}
	return nil
}

// strPtr returns nil for an empty string, otherwise a pointer to it — empty
// Redfish fields become SQL NULL rather than empty-string noise.
func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
