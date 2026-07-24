package actions

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

// Store is the slice of *store.Store the action engine and reconciler
// depend on, kept as an interface so unit tests can substitute an in-memory
// fake without Postgres (the same seam pattern as internal/api.Store and
// internal/inventory.hostStore).
type Store interface {
	// Hosts.
	ListHosts(ctx context.Context) ([]store.Host, error)
	GetHost(ctx context.Context, id uuid.UUID) (store.Host, error)
	SetHostState(ctx context.Context, id uuid.UUID, state string) (store.Host, error)
	SetHostDesiredProfileIfUnset(ctx context.Context, id, profileID uuid.UUID) (store.Host, bool, error)
	MarkHostProvisioned(ctx context.Context, id, profileID uuid.UUID) (store.Host, error)
	GetLatestSnapshot(ctx context.Context, hostID uuid.UUID) (store.Snapshot, error)

	// Profiles and rules.
	GetProfile(ctx context.Context, id uuid.UUID) (store.Profile, error)
	ListRules(ctx context.Context) ([]store.Rule, error)

	// The actions work queue.
	CreateAction(ctx context.Context, p store.CreateActionParams) (store.Action, error)
	GetAction(ctx context.Context, id uuid.UUID) (store.Action, error)
	ClaimQueuedAction(ctx context.Context) (store.Action, error)
	AppendActionStep(ctx context.Context, id uuid.UUID, step, detail string) (store.Action, error)
	FinishAction(ctx context.Context, id uuid.UUID, status string, actionErr *string) (store.Action, error)
	SetActionToken(ctx context.Context, id uuid.UUID, plaintext string) (store.Action, error)
	ReapStaleActions(ctx context.Context, ttl time.Duration) ([]store.Action, error)
	CountActiveActionsByHost(ctx context.Context, hostID uuid.UUID) (int, error)
	CountActionsByHostAndType(ctx context.Context, hostID uuid.UUID, actionType string) (int, error)

	// Inspection tokens (docs/notes/inspection-contract.md): the engine
	// mints one per inspect action and bakes it into the ISO cmdline.
	CreateInspectionToken(ctx context.Context, plaintext, createdBy string, ttl time.Duration) (store.InspectionToken, error)
}
