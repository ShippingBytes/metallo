package api

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

// Store is the subset of *store.Store the API needs. Handlers depend on
// this interface (not the concrete type) so tests can substitute a fake
// without a Postgres instance.
type Store interface {
	ListHosts(ctx context.Context) ([]store.Host, error)
	GetHost(ctx context.Context, id uuid.UUID) (store.Host, error)
	DeleteHost(ctx context.Context, id uuid.UUID) error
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

	// Phase 3 provisioning (docs/03-roadmap.md Phase 3): host labels/pins,
	// profiles, placement rules, and the actions surface. GetLatestSnapshot
	// also makes this interface satisfy actions.DryRunStore, so the rules
	// dry-run handler can hand cfg.Store straight to actions.DryRun.
	UpdateHostLabels(ctx context.Context, id uuid.UUID, labels map[string]string) (store.Host, error)
	SetHostPinned(ctx context.Context, id uuid.UUID, pinned bool) (store.Host, error)
	SetHostDesiredProfile(ctx context.Context, id uuid.UUID, profileID *uuid.UUID) (store.Host, error)
	GetLatestSnapshot(ctx context.Context, hostID uuid.UUID) (store.Snapshot, error)

	CreateProfile(ctx context.Context, p store.ProfileParams) (store.Profile, error)
	GetProfile(ctx context.Context, id uuid.UUID) (store.Profile, error)
	ListProfiles(ctx context.Context) ([]store.Profile, error)
	UpdateProfile(ctx context.Context, id uuid.UUID, p store.ProfileParams) (store.Profile, error)
	DeleteProfile(ctx context.Context, id uuid.UUID) error

	CreateRule(ctx context.Context, p store.RuleParams) (store.Rule, error)
	GetRule(ctx context.Context, id uuid.UUID) (store.Rule, error)
	ListRules(ctx context.Context) ([]store.Rule, error)
	UpdateRule(ctx context.Context, id uuid.UUID, p store.RuleParams) (store.Rule, error)
	DeleteRule(ctx context.Context, id uuid.UUID) error

	CreateAction(ctx context.Context, p store.CreateActionParams) (store.Action, error)
	GetAction(ctx context.Context, id uuid.UUID) (store.Action, error)
	ListActions(ctx context.Context, limit int) ([]store.Action, error)
	ListActionsByHost(ctx context.Context, hostID uuid.UUID) ([]store.Action, error)
	CountActiveActionsByHost(ctx context.Context, hostID uuid.UUID) (int, error)
	ActiveActionHostIDs(ctx context.Context) (map[uuid.UUID]bool, error)
	AuthenticateAction(ctx context.Context, id uuid.UUID, plaintext string) (store.Action, error)
	AppendActionStep(ctx context.Context, id uuid.UUID, step, detail string) (store.Action, error)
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
// real implementation and is wired in by cmd/metallod; api never imports
// internal/discovery directly, keeping the dependency arrow one-directional.
// Run is expected to be long-running; handlers invoke it in a goroutine.
type ScanRunner interface {
	Run(ctx context.Context, scanID uuid.UUID, targets []string, creds []Credential) error
}
