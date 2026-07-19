package api

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/gianarb/prospect/internal/store"
)

// Store is the subset of *store.Store the API needs. Handlers depend on
// this interface (not the concrete type) so tests can substitute a fake
// without a Postgres instance.
type Store interface {
	ListHosts(ctx context.Context) ([]store.Host, error)
	GetHost(ctx context.Context, id uuid.UUID) (store.Host, error)
	CreateScan(ctx context.Context, targets []string) (store.Scan, error)
	FinishScan(ctx context.Context, p store.FinishScanParams) (store.Scan, error)
	GetScan(ctx context.Context, id uuid.UUID) (store.Scan, error)
	ListScans(ctx context.Context) ([]store.Scan, error)

	// Inspection ingestion (docs/notes/inspection-contract.md) plus
	// UpsertHost (already needed by scan recording) together make Store the
	// exact superset internal/inventory.New requires, so handlers can build
	// an inventory.Service directly over cfg.Store — no separate Config
	// field or extra wiring required.
	UpsertHost(ctx context.Context, p store.UpsertHostParams) (store.Host, error)
	FindHostBySystemID(ctx context.Context, systemID string) (store.Host, error)
	InsertSnapshot(ctx context.Context, p store.InsertSnapshotParams) (store.Snapshot, error)
	UpdateHostFacts(ctx context.Context, p store.UpdateHostFactsParams) (store.Host, error)
	ListSnapshotsByHost(ctx context.Context, hostID uuid.UUID) ([]store.Snapshot, error)

	// Phase 1 security (docs/02-architecture.md §6). These methods also make
	// the concrete *store.Store satisfy auth.AuditStore and
	// auth.InspectionTokenStore structurally, so cfg.Store can be passed
	// straight to the auth middleware constructors.
	InsertAuditEntry(ctx context.Context, p store.InsertAuditEntryParams) (store.AuditEntry, error)
	ListAuditEntries(ctx context.Context, limit int) ([]store.AuditEntry, error)
	CreateInspectionToken(ctx context.Context, plaintext, createdBy string, ttl time.Duration) (store.InspectionToken, error)
	ConsumeInspectionToken(ctx context.Context, plaintext string) (store.InspectionToken, error)
}

// Credential is a BMC credential candidate submitted with a scan request.
// It is only ever held in memory for the duration of the scan and passed to
// the ScanRunner — never persisted or logged (docs/02-architecture.md §6:
// "Secrets... Never returned by any API").
type Credential struct {
	Username string
	Password string
}

// ScanRunner executes a discovery scan. internal/discovery provides the
// real implementation and is wired in by cmd/prospectd; api never imports
// internal/discovery directly, keeping the dependency arrow one-directional.
// Run is expected to be long-running; handlers invoke it in a goroutine.
type ScanRunner interface {
	Run(ctx context.Context, scanID uuid.UUID, targets []string, creds []Credential) error
}
