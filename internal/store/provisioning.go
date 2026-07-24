package store

// Phase 3 provisioning storage: host profiles, placement rules, and the
// actions work queue (docs/02-architecture.md §2/§4, migration 0004). Same
// conventions as store.go — domain-shaped Go types wrapping the
// sqlc-generated storedb layer, so callers never import pgtype/storedb.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/shippingbytes/metallo/internal/store/storedb"
)

// Action statuses (actions.status). Queued work is claimed by the engine via
// ClaimQueuedAction; succeeded/failed are terminal.
const (
	ActionQueued    = "queued"
	ActionRunning   = "running"
	ActionSucceeded = "succeeded"
	ActionFailed    = "failed"
)

// Action types (actions.type).
const (
	ActionTypeInspect   = "inspect"
	ActionTypeProvision = "provision"
)

// Host lifecycle states this phase's reconciler/engine writes
// (docs/02-architecture.md §2; discovery's default is "discovered" and
// inspection ingestion writes "inspected" — both predate this file).
const (
	HostStateDiscovered   = "discovered"
	HostStateInspected    = "inspected"
	HostStateProvisioning = "provisioning"
	HostStateProvisioned  = "provisioned"
	HostStateFailed       = "failed"
	HostStateAmbiguous    = "ambiguous"
)

// --- Profiles ---

// Profile is the domain-shaped view of a host_profiles row: a reusable
// DesiredState template (docs/02-architecture.md §2 HostProfile). The image
// is a zstd-compressed raw disk image per the provisioning contract;
// SeedUserData is a cloud-init user-data Go text/template rendered per host
// at provision time (fields under .Host — see internal/actions).
type Profile struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	ImageURL     string    `json:"image_url"`
	ImageSHA256  string    `json:"image_sha256"`
	SeedUserData string    `json:"seed_user_data,omitempty"`
	Description  string    `json:"description,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// ProfileParams is the input to CreateProfile/UpdateProfile.
type ProfileParams struct {
	Name         string
	ImageURL     string
	ImageSHA256  string
	SeedUserData string
	Description  string
}

// CreateProfile inserts a host profile. A duplicate name surfaces as the
// underlying unique-violation error.
func (s *Store) CreateProfile(ctx context.Context, p ProfileParams) (Profile, error) {
	row, err := s.q.CreateProfile(ctx, storedb.CreateProfileParams{
		Name:         p.Name,
		ImageUrl:     p.ImageURL,
		ImageSha256:  p.ImageSHA256,
		SeedUserData: strPtrOrNil(p.SeedUserData),
		Description:  strPtrOrNil(p.Description),
	})
	if err != nil {
		return Profile{}, fmt.Errorf("creating profile: %w", err)
	}
	return profileFromRow(row), nil
}

// GetProfile fetches one profile by id. Returns ErrNotFound if absent.
func (s *Store) GetProfile(ctx context.Context, id uuid.UUID) (Profile, error) {
	row, err := s.q.GetProfile(ctx, toPgUUID(id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Profile{}, ErrNotFound
		}
		return Profile{}, fmt.Errorf("getting profile: %w", err)
	}
	return profileFromRow(row), nil
}

// ListProfiles returns every profile, ordered by name.
func (s *Store) ListProfiles(ctx context.Context) ([]Profile, error) {
	rows, err := s.q.ListProfiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing profiles: %w", err)
	}
	out := make([]Profile, 0, len(rows))
	for _, r := range rows {
		out = append(out, profileFromRow(r))
	}
	return out, nil
}

// UpdateProfile replaces every mutable field of a profile. Returns
// ErrNotFound if absent.
func (s *Store) UpdateProfile(ctx context.Context, id uuid.UUID, p ProfileParams) (Profile, error) {
	row, err := s.q.UpdateProfile(ctx, storedb.UpdateProfileParams{
		ID:           toPgUUID(id),
		Name:         p.Name,
		ImageUrl:     p.ImageURL,
		ImageSha256:  p.ImageSHA256,
		SeedUserData: strPtrOrNil(p.SeedUserData),
		Description:  strPtrOrNil(p.Description),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Profile{}, ErrNotFound
		}
		return Profile{}, fmt.Errorf("updating profile: %w", err)
	}
	return profileFromRow(row), nil
}

// DeleteProfile removes a profile. Returns ErrNotFound when no row matched.
// Rules referencing it are cascade-deleted; hosts referencing it get their
// profile pointer nulled (migration 0004 FK actions).
func (s *Store) DeleteProfile(ctx context.Context, id uuid.UUID) error {
	n, err := s.q.DeleteProfile(ctx, toPgUUID(id))
	if err != nil {
		return fmt.Errorf("deleting profile: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteHost removes a host. Its actions and inspection snapshots cascade
// (ON DELETE CASCADE). The service layer (api.DeleteHost) guards against
// deleting a host with an in-flight action. Returns ErrNotFound when no row
// matched.
func (s *Store) DeleteHost(ctx context.Context, id uuid.UUID) error {
	n, err := s.q.DeleteHost(ctx, toPgUUID(id))
	if err != nil {
		return fmt.Errorf("deleting host: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func profileFromRow(r storedb.HostProfile) Profile {
	return Profile{
		ID:           fromPgUUID(r.ID),
		Name:         r.Name,
		ImageURL:     r.ImageUrl,
		ImageSHA256:  r.ImageSha256,
		SeedUserData: derefStr(r.SeedUserData),
		Description:  derefStr(r.Description),
		CreatedAt:    fromPgTimestamptz(r.CreatedAt),
		UpdatedAt:    fromPgTimestamptz(r.UpdatedAt),
	}
}

// --- Placement rules ---

// Rule is the domain-shaped view of a placement_rules row: a CEL selector
// over facts+labels bound to a profile with an integer priority
// (docs/02-architecture.md §2). The selector is validated with
// internal/rules.Compile at the API layer on every write; the store treats
// it as opaque text.
type Rule struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Priority  int       `json:"priority"`
	Selector  string    `json:"selector"`
	ProfileID uuid.UUID `json:"profile_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RuleParams is the input to CreateRule/UpdateRule.
type RuleParams struct {
	Name      string
	Priority  int
	Selector  string
	ProfileID uuid.UUID
}

// CreateRule inserts a placement rule.
func (s *Store) CreateRule(ctx context.Context, p RuleParams) (Rule, error) {
	row, err := s.q.CreateRule(ctx, storedb.CreateRuleParams{
		Name:      p.Name,
		Priority:  int32(p.Priority),
		Selector:  p.Selector,
		ProfileID: toPgUUID(p.ProfileID),
	})
	if err != nil {
		return Rule{}, fmt.Errorf("creating rule: %w", err)
	}
	return ruleFromRow(row), nil
}

// GetRule fetches one rule by id. Returns ErrNotFound if absent.
func (s *Store) GetRule(ctx context.Context, id uuid.UUID) (Rule, error) {
	row, err := s.q.GetRule(ctx, toPgUUID(id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Rule{}, ErrNotFound
		}
		return Rule{}, fmt.Errorf("getting rule: %w", err)
	}
	return ruleFromRow(row), nil
}

// ListRules returns every rule, highest priority first.
func (s *Store) ListRules(ctx context.Context) ([]Rule, error) {
	rows, err := s.q.ListRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing rules: %w", err)
	}
	out := make([]Rule, 0, len(rows))
	for _, r := range rows {
		out = append(out, ruleFromRow(r))
	}
	return out, nil
}

// UpdateRule replaces every mutable field of a rule. Returns ErrNotFound if
// absent.
func (s *Store) UpdateRule(ctx context.Context, id uuid.UUID, p RuleParams) (Rule, error) {
	row, err := s.q.UpdateRule(ctx, storedb.UpdateRuleParams{
		ID:        toPgUUID(id),
		Name:      p.Name,
		Priority:  int32(p.Priority),
		Selector:  p.Selector,
		ProfileID: toPgUUID(p.ProfileID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Rule{}, ErrNotFound
		}
		return Rule{}, fmt.Errorf("updating rule: %w", err)
	}
	return ruleFromRow(row), nil
}

// DeleteRule removes a rule. Returns ErrNotFound when no row matched.
func (s *Store) DeleteRule(ctx context.Context, id uuid.UUID) error {
	n, err := s.q.DeleteRule(ctx, toPgUUID(id))
	if err != nil {
		return fmt.Errorf("deleting rule: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func ruleFromRow(r storedb.PlacementRule) Rule {
	return Rule{
		ID:        fromPgUUID(r.ID),
		Name:      r.Name,
		Priority:  int(r.Priority),
		Selector:  r.Selector,
		ProfileID: fromPgUUID(r.ProfileID),
		CreatedAt: fromPgTimestamptz(r.CreatedAt),
		UpdatedAt: fromPgTimestamptz(r.UpdatedAt),
	}
}

// --- Actions (the work queue) ---

// ActionStep is one entry of an action's append-only step log
// (docs/02-architecture.md §4: "Action failed with step-level logs").
type ActionStep struct {
	At     time.Time `json:"at"`
	Step   string    `json:"step"`
	Detail string    `json:"detail,omitempty"`
}

// Action is the domain-shaped view of an actions row: one tracked, one-shot
// operation (inspect | provision) against one host. The per-action boot
// token's hash never leaves this package — see AuthenticateAction.
type Action struct {
	ID         uuid.UUID    `json:"id"`
	HostID     uuid.UUID    `json:"host_id"`
	Type       string       `json:"type"`
	Status     string       `json:"status"`
	Steps      []ActionStep `json:"steps"`
	Error      *string      `json:"error,omitempty"`
	CreatedBy  string       `json:"created_by"`
	CreatedAt  time.Time    `json:"created_at"`
	StartedAt  *time.Time   `json:"started_at,omitempty"`
	FinishedAt *time.Time   `json:"finished_at,omitempty"`
}

// ErrActionTokenInvalid is returned by AuthenticateAction when the presented
// token does not match — undifferentiated (unknown action vs wrong token),
// like ErrTokenInvalid.
var ErrActionTokenInvalid = errors.New("store: action token invalid")

// hashActionToken mirrors hashInspectionToken: only the SHA-256 of a
// per-action boot token is ever persisted.
func hashActionToken(plaintext string) []byte {
	sum := sha256.Sum256([]byte(plaintext))
	return sum[:]
}

// CreateActionParams is the input to CreateAction. TokenPlaintext, when
// non-empty, is hashed and stored so the ramdisk agent's status reports (and
// its seed fetch, via the token-in-URL boot asset path) can be
// authenticated; the plaintext itself is never persisted.
type CreateActionParams struct {
	HostID         uuid.UUID
	Type           string
	CreatedBy      string
	TokenPlaintext string
}

// CreateAction enqueues one action in status "queued".
func (s *Store) CreateAction(ctx context.Context, p CreateActionParams) (Action, error) {
	var tokenHash []byte
	if p.TokenPlaintext != "" {
		tokenHash = hashActionToken(p.TokenPlaintext)
	}
	row, err := s.q.CreateAction(ctx, storedb.CreateActionParams{
		HostID:    toPgUUID(p.HostID),
		Type:      p.Type,
		CreatedBy: p.CreatedBy,
		TokenHash: tokenHash,
	})
	if err != nil {
		return Action{}, fmt.Errorf("creating action: %w", err)
	}
	return actionFromRow(row), nil
}

// SetActionToken stores the SHA-256 hash of a per-action boot token minted
// by the engine at execution time. The plaintext is never persisted — it
// travels only on the boot ISO's kernel cmdline.
func (s *Store) SetActionToken(ctx context.Context, id uuid.UUID, plaintext string) (Action, error) {
	row, err := s.q.SetActionTokenHash(ctx, storedb.SetActionTokenHashParams{
		ID:        toPgUUID(id),
		TokenHash: hashActionToken(plaintext),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Action{}, ErrNotFound
		}
		return Action{}, fmt.Errorf("setting action token: %w", err)
	}
	return actionFromRow(row), nil
}

// GetAction fetches one action by id. Returns ErrNotFound if absent.
func (s *Store) GetAction(ctx context.Context, id uuid.UUID) (Action, error) {
	row, err := s.q.GetAction(ctx, toPgUUID(id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Action{}, ErrNotFound
		}
		return Action{}, fmt.Errorf("getting action: %w", err)
	}
	return actionFromRow(row), nil
}

// AuthenticateAction validates a per-action boot token: the action must
// exist and carry the hash of plaintext. Used by the provisioning report
// endpoint (X-Metallo-Token) — multi-use for the lifetime of one action,
// unlike single-use inspection tokens, because one provision emits several
// reports (docs/notes/provisioning-contract.md).
func (s *Store) AuthenticateAction(ctx context.Context, id uuid.UUID, plaintext string) (Action, error) {
	row, err := s.q.GetAction(ctx, toPgUUID(id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Action{}, ErrActionTokenInvalid
		}
		return Action{}, fmt.Errorf("authenticating action: %w", err)
	}
	if plaintext == "" || len(row.TokenHash) == 0 {
		return Action{}, ErrActionTokenInvalid
	}
	want := hashActionToken(plaintext)
	if subtle.ConstantTimeCompare(row.TokenHash, want) != 1 {
		return Action{}, ErrActionTokenInvalid
	}
	return actionFromRow(row), nil
}

// ListActions returns the newest `limit` actions across all hosts.
func (s *Store) ListActions(ctx context.Context, limit int) ([]Action, error) {
	rows, err := s.q.ListActions(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("listing actions: %w", err)
	}
	out := make([]Action, 0, len(rows))
	for _, r := range rows {
		out = append(out, actionFromRow(r))
	}
	return out, nil
}

// ListActionsByHost returns every action for one host, newest first.
func (s *Store) ListActionsByHost(ctx context.Context, hostID uuid.UUID) ([]Action, error) {
	rows, err := s.q.ListActionsByHost(ctx, toPgUUID(hostID))
	if err != nil {
		return nil, fmt.Errorf("listing actions for host %s: %w", hostID, err)
	}
	out := make([]Action, 0, len(rows))
	for _, r := range rows {
		out = append(out, actionFromRow(r))
	}
	return out, nil
}

// ClaimQueuedAction atomically claims the oldest queued action (FOR UPDATE
// SKIP LOCKED — safe under concurrent workers/replicas), flipping it to
// running. Returns ErrNotFound when the queue is empty.
func (s *Store) ClaimQueuedAction(ctx context.Context) (Action, error) {
	row, err := s.q.ClaimQueuedAction(ctx)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Action{}, ErrNotFound
		}
		return Action{}, fmt.Errorf("claiming queued action: %w", err)
	}
	return actionFromRow(row), nil
}

// AppendActionStep appends one {at, step, detail} entry to the action's
// append-only step log. The timestamp is stamped here so callers can't
// rewrite history.
func (s *Store) AppendActionStep(ctx context.Context, id uuid.UUID, step, detail string) (Action, error) {
	entry, err := json.Marshal([]ActionStep{{At: time.Now().UTC(), Step: step, Detail: detail}})
	if err != nil {
		return Action{}, fmt.Errorf("marshaling action step: %w", err)
	}
	row, err := s.q.AppendActionStep(ctx, storedb.AppendActionStepParams{
		ID:   toPgUUID(id),
		Step: entry,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Action{}, ErrNotFound
		}
		return Action{}, fmt.Errorf("appending action step: %w", err)
	}
	return actionFromRow(row), nil
}

// FinishAction records the terminal status ("succeeded" | "failed") and, for
// failures, the error message.
func (s *Store) FinishAction(ctx context.Context, id uuid.UUID, status string, actionErr *string) (Action, error) {
	row, err := s.q.FinishAction(ctx, storedb.FinishActionParams{
		ID:     toPgUUID(id),
		Status: status,
		Error:  actionErr,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Action{}, ErrNotFound
		}
		return Action{}, fmt.Errorf("finishing action: %w", err)
	}
	return actionFromRow(row), nil
}

// ReapStaleActions flips running actions whose started_at is older than ttl to
// failed, stamping finished_at and an explanatory error. Returns the reaped
// actions so the caller can log them. The action engine runs this on a timer
// as a crash-safety net: the in-process InspectTimeout/ProvisionTimeout only
// bound a live worker, so an action whose worker died stays "running" and
// blocks its host forever (CountActiveActionsByHost counts running as active)
// — reaping frees the host for the reconciler's next tick
// (docs/02-architecture.md §4). Idempotent and safe across engine replicas.
func (s *Store) ReapStaleActions(ctx context.Context, ttl time.Duration) ([]Action, error) {
	cutoff := time.Now().Add(-ttl)
	msg := fmt.Sprintf("action timed out: running longer than %s (reaped by stale-action sweeper)", ttl)
	rows, err := s.q.ReapStaleActions(ctx, storedb.ReapStaleActionsParams{
		Cutoff: pgtype.Timestamptz{Time: cutoff, Valid: true},
		Error:  &msg,
	})
	if err != nil {
		return nil, fmt.Errorf("reaping stale actions: %w", err)
	}
	out := make([]Action, 0, len(rows))
	for _, r := range rows {
		out = append(out, actionFromRow(r))
	}
	return out, nil
}

// CountActiveActionsByHost returns how many queued/running actions a host
// has — the reconciler's "one thing at a time per host" guard.
func (s *Store) CountActiveActionsByHost(ctx context.Context, hostID uuid.UUID) (int, error) {
	n, err := s.q.CountActiveActionsByHost(ctx, toPgUUID(hostID))
	if err != nil {
		return 0, fmt.Errorf("counting active actions for host %s: %w", hostID, err)
	}
	return int(n), nil
}

// ActiveActionHostIDs returns the set of host_ids that currently have a queued
// or running action, in one query. The UI hosts-table poll uses it to mark
// in-flight rows without N per-host probes.
func (s *Store) ActiveActionHostIDs(ctx context.Context) (map[uuid.UUID]bool, error) {
	ids, err := s.q.ActiveActionHostIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing active-action host ids: %w", err)
	}
	out := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		if id.Valid {
			out[fromPgUUID(id)] = true
		}
	}
	return out, nil
}

// CountActionsByHostAndType returns how many actions of one type (any
// status) a host has ever had — the auto-inspect once-only guard.
func (s *Store) CountActionsByHostAndType(ctx context.Context, hostID uuid.UUID, actionType string) (int, error) {
	n, err := s.q.CountActionsByHostAndType(ctx, storedb.CountActionsByHostAndTypeParams{
		HostID: toPgUUID(hostID),
		Type:   actionType,
	})
	if err != nil {
		return 0, fmt.Errorf("counting %s actions for host %s: %w", actionType, hostID, err)
	}
	return int(n), nil
}

// CountActiveActions returns the total number of queued/running actions.
func (s *Store) CountActiveActions(ctx context.Context) (int, error) {
	n, err := s.q.CountActiveActions(ctx)
	if err != nil {
		return 0, fmt.Errorf("counting active actions: %w", err)
	}
	return int(n), nil
}

func actionFromRow(r storedb.Action) Action {
	var steps []ActionStep
	if len(r.Steps) > 0 {
		// A decode failure leaves steps nil rather than failing the whole
		// read; the raw jsonb stays in the table.
		_ = json.Unmarshal(r.Steps, &steps)
	}
	if steps == nil {
		steps = []ActionStep{}
	}
	return Action{
		ID:         fromPgUUID(r.ID),
		HostID:     fromPgUUID(r.HostID),
		Type:       r.Type,
		Status:     r.Status,
		Steps:      steps,
		Error:      r.Error,
		CreatedBy:  r.CreatedBy,
		CreatedAt:  fromPgTimestamptz(r.CreatedAt),
		StartedAt:  optionalTimestamptz(r.StartedAt),
		FinishedAt: optionalTimestamptz(r.FinishedAt),
	}
}

// --- Host lifecycle / labels / pins ---

// CountHostsByState returns the current host count per lifecycle state — the
// cheap COUNT ... GROUP BY feeding the metallo_hosts_by_state gauge
// (docs/02-architecture.md §7).
func (s *Store) CountHostsByState(ctx context.Context) (map[string]int, error) {
	rows, err := s.q.CountHostsByState(ctx)
	if err != nil {
		return nil, fmt.Errorf("counting hosts by state: %w", err)
	}
	out := make(map[string]int, len(rows))
	for _, r := range rows {
		out[r.State] = int(r.N)
	}
	return out, nil
}

// UpdateHostLabels replaces the host's labels map wholesale. The merge
// policy (system-owned auto keys vs user keys) is the caller's concern.
func (s *Store) UpdateHostLabels(ctx context.Context, id uuid.UUID, labels map[string]string) (Host, error) {
	if labels == nil {
		labels = map[string]string{}
	}
	b, err := json.Marshal(labels)
	if err != nil {
		return Host{}, fmt.Errorf("marshaling labels: %w", err)
	}
	row, err := s.q.UpdateHostLabels(ctx, storedb.UpdateHostLabelsParams{
		ID:     toPgUUID(id),
		Labels: b,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Host{}, ErrNotFound
		}
		return Host{}, fmt.Errorf("updating host labels: %w", err)
	}
	return hostFromRow(row), nil
}

// SetHostPinned sets/clears the host's rule-evaluation pin (an explicit
// per-host DesiredState always beats rules — docs/02-architecture.md §2).
func (s *Store) SetHostPinned(ctx context.Context, id uuid.UUID, pinned bool) (Host, error) {
	row, err := s.q.SetHostPinned(ctx, storedb.SetHostPinnedParams{
		ID:     toPgUUID(id),
		Pinned: pinned,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Host{}, ErrNotFound
		}
		return Host{}, fmt.Errorf("setting host pinned: %w", err)
	}
	return hostFromRow(row), nil
}

// SetHostState writes a lifecycle state transition. Only the
// reconciler/action engine should call this (states are observations, not
// commands — docs/02-architecture.md §2).
func (s *Store) SetHostState(ctx context.Context, id uuid.UUID, state string) (Host, error) {
	row, err := s.q.SetHostState(ctx, storedb.SetHostStateParams{
		ID:    toPgUUID(id),
		State: state,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Host{}, ErrNotFound
		}
		return Host{}, fmt.Errorf("setting host state: %w", err)
	}
	return hostFromRow(row), nil
}

// SetHostDesiredProfile sets (or, with nil, clears) the desired profile
// unconditionally — the explicit-operator path.
func (s *Store) SetHostDesiredProfile(ctx context.Context, id uuid.UUID, profileID *uuid.UUID) (Host, error) {
	row, err := s.q.SetHostDesiredProfile(ctx, storedb.SetHostDesiredProfileParams{
		ID:               toPgUUID(id),
		DesiredProfileID: toPgUUIDPtr(profileID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Host{}, ErrNotFound
		}
		return Host{}, fmt.Errorf("setting host desired profile: %w", err)
	}
	return hostFromRow(row), nil
}

// SetHostDesiredProfileIfUnset stamps the desired profile only when the slot
// is currently NULL — the reconciler's rule-driven path. Returns (host,
// true) when the stamp landed, (zero, false) when the slot was already taken
// (a rule-driven CHANGE requires explicit confirmation, never auto-applied —
// docs/02-architecture.md §2).
func (s *Store) SetHostDesiredProfileIfUnset(ctx context.Context, id, profileID uuid.UUID) (Host, bool, error) {
	row, err := s.q.SetHostDesiredProfileIfUnset(ctx, storedb.SetHostDesiredProfileIfUnsetParams{
		ID:               toPgUUID(id),
		DesiredProfileID: toPgUUID(profileID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Host{}, false, nil
		}
		return Host{}, false, fmt.Errorf("stamping host desired profile: %w", err)
	}
	return hostFromRow(row), true, nil
}

// MarkHostProvisioned records a successful provision: state "provisioned"
// and provisioned_profile_id = the profile that was written to disk.
func (s *Store) MarkHostProvisioned(ctx context.Context, id, profileID uuid.UUID) (Host, error) {
	row, err := s.q.MarkHostProvisioned(ctx, storedb.MarkHostProvisionedParams{
		ID:                   toPgUUID(id),
		ProvisionedProfileID: toPgUUID(profileID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Host{}, ErrNotFound
		}
		return Host{}, fmt.Errorf("marking host provisioned: %w", err)
	}
	return hostFromRow(row), nil
}

// --- helpers ---

func strPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func optionalPgUUID(u pgtype.UUID) *uuid.UUID {
	if !u.Valid {
		return nil
	}
	id := uuid.UUID(u.Bytes)
	return &id
}

func toPgUUIDPtr(p *uuid.UUID) pgtype.UUID {
	if p == nil {
		return pgtype.UUID{}
	}
	return toPgUUID(*p)
}

func labelsFromJSON(b []byte) map[string]string {
	m := map[string]string{}
	if len(b) > 0 {
		_ = json.Unmarshal(b, &m)
	}
	return m
}
