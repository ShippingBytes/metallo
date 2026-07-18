package api

import (
	"context"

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
