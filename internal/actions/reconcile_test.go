package actions

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

// fakeStore is an in-memory actions.Store for reconciler unit tests.
type fakeStore struct {
	hosts     map[uuid.UUID]store.Host
	snapshots map[uuid.UUID]store.Snapshot
	profiles  map[uuid.UUID]store.Profile
	rules     []store.Rule
	actions   map[uuid.UUID]store.Action
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		hosts:     map[uuid.UUID]store.Host{},
		snapshots: map[uuid.UUID]store.Snapshot{},
		profiles:  map[uuid.UUID]store.Profile{},
		actions:   map[uuid.UUID]store.Action{},
	}
}

func (f *fakeStore) ListHosts(ctx context.Context) ([]store.Host, error) {
	out := make([]store.Host, 0, len(f.hosts))
	for _, h := range f.hosts {
		out = append(out, h)
	}
	return out, nil
}

func (f *fakeStore) GetHost(ctx context.Context, id uuid.UUID) (store.Host, error) {
	h, ok := f.hosts[id]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
	return h, nil
}

func (f *fakeStore) DeleteHost(ctx context.Context, id uuid.UUID) error {
	if _, ok := f.hosts[id]; !ok {
		return store.ErrNotFound
	}
	delete(f.hosts, id)
	return nil
}

func (f *fakeStore) SetHostState(ctx context.Context, id uuid.UUID, state string) (store.Host, error) {
	h := f.hosts[id]
	h.State = state
	f.hosts[id] = h
	return h, nil
}

func (f *fakeStore) SetHostDesiredProfileIfUnset(ctx context.Context, id, profileID uuid.UUID) (store.Host, bool, error) {
	h := f.hosts[id]
	if h.DesiredProfileID != nil {
		return store.Host{}, false, nil
	}
	h.DesiredProfileID = &profileID
	f.hosts[id] = h
	return h, true, nil
}

func (f *fakeStore) MarkHostProvisioned(ctx context.Context, id, profileID uuid.UUID) (store.Host, error) {
	h := f.hosts[id]
	h.State = store.HostStateProvisioned
	h.ProvisionedProfileID = &profileID
	f.hosts[id] = h
	return h, nil
}

func (f *fakeStore) GetLatestSnapshot(ctx context.Context, hostID uuid.UUID) (store.Snapshot, error) {
	s, ok := f.snapshots[hostID]
	if !ok {
		return store.Snapshot{}, store.ErrNotFound
	}
	return s, nil
}

func (f *fakeStore) GetProfile(ctx context.Context, id uuid.UUID) (store.Profile, error) {
	p, ok := f.profiles[id]
	if !ok {
		return store.Profile{}, store.ErrNotFound
	}
	return p, nil
}

func (f *fakeStore) ListRules(ctx context.Context) ([]store.Rule, error) {
	return append([]store.Rule(nil), f.rules...), nil
}

func (f *fakeStore) CreateAction(ctx context.Context, p store.CreateActionParams) (store.Action, error) {
	a := store.Action{ID: uuid.New(), HostID: p.HostID, Type: p.Type, Status: store.ActionQueued,
		CreatedBy: p.CreatedBy, CreatedAt: time.Now()}
	f.actions[a.ID] = a
	return a, nil
}

func (f *fakeStore) GetAction(ctx context.Context, id uuid.UUID) (store.Action, error) {
	a, ok := f.actions[id]
	if !ok {
		return store.Action{}, store.ErrNotFound
	}
	return a, nil
}

func (f *fakeStore) ClaimQueuedAction(ctx context.Context) (store.Action, error) {
	for id, a := range f.actions {
		if a.Status == store.ActionQueued {
			a.Status = store.ActionRunning
			f.actions[id] = a
			return a, nil
		}
	}
	return store.Action{}, store.ErrNotFound
}

func (f *fakeStore) AppendActionStep(ctx context.Context, id uuid.UUID, step, detail string) (store.Action, error) {
	a := f.actions[id]
	a.Steps = append(a.Steps, store.ActionStep{At: time.Now(), Step: step, Detail: detail})
	f.actions[id] = a
	return a, nil
}

func (f *fakeStore) FinishAction(ctx context.Context, id uuid.UUID, status string, actionErr *string) (store.Action, error) {
	a := f.actions[id]
	a.Status = status
	a.Error = actionErr
	f.actions[id] = a
	return a, nil
}

func (f *fakeStore) SetActionToken(ctx context.Context, id uuid.UUID, plaintext string) (store.Action, error) {
	return f.actions[id], nil
}

func (f *fakeStore) CountActiveActionsByHost(ctx context.Context, hostID uuid.UUID) (int, error) {
	n := 0
	for _, a := range f.actions {
		if a.HostID == hostID && (a.Status == store.ActionQueued || a.Status == store.ActionRunning) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ActiveActionHostIDs(ctx context.Context) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for _, a := range f.actions {
		if a.Status == store.ActionQueued || a.Status == store.ActionRunning {
			out[a.HostID] = true
		}
	}
	return out, nil
}

func (f *fakeStore) CountActionsByHostAndType(ctx context.Context, hostID uuid.UUID, actionType string) (int, error) {
	n := 0
	for _, a := range f.actions {
		if a.HostID == hostID && a.Type == actionType {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ReapStaleActions(ctx context.Context, ttl time.Duration) ([]store.Action, error) {
	cutoff := time.Now().Add(-ttl)
	msg := "action timed out (reaped by stale-action sweeper)"
	var reaped []store.Action
	for id, a := range f.actions {
		if a.Status != store.ActionRunning || a.StartedAt == nil {
			continue
		}
		if a.StartedAt.Before(cutoff) {
			a.Status = store.ActionFailed
			a.Error = &msg
			now := time.Now()
			a.FinishedAt = &now
			f.actions[id] = a
			reaped = append(reaped, a)
		}
	}
	return reaped, nil
}

func (f *fakeStore) CreateInspectionToken(ctx context.Context, plaintext, createdBy string, ttl time.Duration) (store.InspectionToken, error) {
	return store.InspectionToken{ID: uuid.New(), CreatedBy: createdBy, ExpiresAt: time.Now().Add(ttl)}, nil
}

// --- helpers ---

func (f *fakeStore) addProfile(name string) store.Profile {
	p := store.Profile{ID: uuid.New(), Name: name, ImageURL: "http://x/i.zst", ImageSHA256: "00"}
	f.profiles[p.ID] = p
	return p
}

func (f *fakeStore) addRule(name string, prio int, selector string, profile store.Profile) {
	f.rules = append(f.rules, store.Rule{ID: uuid.New(), Name: name, Priority: prio, Selector: selector, ProfileID: profile.ID})
}

func (f *fakeStore) addHost(state string, labels map[string]string, withFacts bool) store.Host {
	h := store.Host{ID: uuid.New(), SystemID: uuid.NewString(), State: state, Labels: labels}
	if withFacts {
		now := time.Now()
		h.InspectedAt = &now
		manifest, _ := json.Marshal(map[string]any{
			"schema_version": 1,
			"system_uuid":    h.SystemID,
			"facts": map[string]any{
				"system": map[string]any{"manufacturer": "QEMU", "product": "q35", "serial": "s"},
				"cpu":    map[string]any{"arch": "amd64", "model": "x", "sockets": 1, "cores": 1, "threads": 1},
				"memory": map[string]any{"total_bytes": 1 << 30},
				"disks":  []any{}, "nics": []any{},
			},
		})
		f.snapshots[h.ID] = store.Snapshot{ID: uuid.New(), HostID: h.ID, Manifest: manifest}
	}
	f.hosts[h.ID] = h
	return h
}

func (f *fakeStore) actionsFor(hostID uuid.UUID, typ string) []store.Action {
	var out []store.Action
	for _, a := range f.actions {
		if a.HostID == hostID && a.Type == typ {
			out = append(out, a)
		}
	}
	return out
}

func newTestReconciler(f *fakeStore) *Reconciler {
	return NewReconciler(ReconcilerConfig{Store: f, Interval: time.Hour, AutoInspect: true})
}

// --- tests ---

func TestReconcileAutoInspectOnceOnly(t *testing.T) {
	f := newFakeStore()
	h := f.addHost(store.HostStateDiscovered, nil, false)
	r := newTestReconciler(f)
	ctx := context.Background()

	if err := r.ReconcileOnce(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := f.actionsFor(h.ID, store.ActionTypeInspect); len(got) != 1 {
		t.Fatalf("inspect actions = %d, want 1", len(got))
	}

	// Second tick: still queued -> no new action.
	if err := r.ReconcileOnce(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := f.actionsFor(h.ID, store.ActionTypeInspect); len(got) != 1 {
		t.Fatalf("inspect actions after 2nd tick = %d, want 1", len(got))
	}

	// Even a FAILED inspect is never silently re-run (no boot loop):
	// operators retry explicitly.
	for id, a := range f.actions {
		a.Status = store.ActionFailed
		f.actions[id] = a
	}
	if err := r.ReconcileOnce(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := f.actionsFor(h.ID, store.ActionTypeInspect); len(got) != 1 {
		t.Fatalf("inspect actions after failure = %d, want 1 (no auto-retry)", len(got))
	}
}

func TestReconcileMatchStampsAndProvisions(t *testing.T) {
	f := newFakeStore()
	prof := f.addProfile("worker")
	f.addRule("lab", 10, `labels["vendor"] == "qemu"`, prof)
	h := f.addHost(store.HostStateInspected, map[string]string{"vendor": "qemu"}, true)
	r := newTestReconciler(f)
	ctx := context.Background()

	if err := r.ReconcileOnce(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := f.hosts[h.ID]
	if got.DesiredProfileID == nil || *got.DesiredProfileID != prof.ID {
		t.Fatalf("desired = %v, want %s", got.DesiredProfileID, prof.ID)
	}
	if acts := f.actionsFor(h.ID, store.ActionTypeProvision); len(acts) != 1 || acts[0].CreatedBy != ReconcilerPrincipal {
		t.Fatalf("provision actions = %+v, want 1 by reconciler", acts)
	}

	// Idempotency: while the action is in flight, nothing new.
	if err := r.ReconcileOnce(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if acts := f.actionsFor(h.ID, store.ActionTypeProvision); len(acts) != 1 {
		t.Fatalf("provision actions after 2nd tick = %d, want 1", len(acts))
	}

	// Once provisioned (desired == provisioned, state provisioned): the
	// reconciler never reprovisions.
	for id, a := range f.actions {
		a.Status = store.ActionSucceeded
		f.actions[id] = a
	}
	if _, err := f.MarkHostProvisioned(ctx, h.ID, prof.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.ReconcileOnce(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if acts := f.actionsFor(h.ID, store.ActionTypeProvision); len(acts) != 1 {
		t.Fatalf("provision actions after provisioned = %d, want 1 (no auto-reprovision)", len(acts))
	}
}

func TestReconcileRuleChangeIsPendingDiffNotApplied(t *testing.T) {
	f := newFakeStore()
	oldProf := f.addProfile("old")
	newProf := f.addProfile("new")
	h := f.addHost(store.HostStateInspected, map[string]string{"vendor": "qemu"}, true)
	// Host already assigned oldProf; the rules now say newProf.
	hh := f.hosts[h.ID]
	hh.DesiredProfileID = &oldProf.ID
	hh.ProvisionedProfileID = &oldProf.ID
	f.hosts[h.ID] = hh
	f.addRule("changed", 10, `labels["vendor"] == "qemu"`, newProf)

	r := newTestReconciler(f)
	if err := r.ReconcileOnce(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := f.hosts[h.ID]
	if *got.DesiredProfileID != oldProf.ID {
		t.Fatalf("desired changed to %v — a rule-driven change must NOT be auto-applied", got.DesiredProfileID)
	}
	if acts := f.actionsFor(h.ID, store.ActionTypeProvision); len(acts) != 0 {
		t.Fatalf("provision enqueued for a pending diff: %+v", acts)
	}
}

func TestReconcileAmbiguousParksAndUnparks(t *testing.T) {
	f := newFakeStore()
	p1 := f.addProfile("p1")
	p2 := f.addProfile("p2")
	// Same priority, different profiles: ambiguous.
	f.addRule("r1", 10, `labels["vendor"] == "qemu"`, p1)
	f.addRule("r2", 10, `labels["vendor"] == "qemu"`, p2)
	h := f.addHost(store.HostStateInspected, map[string]string{"vendor": "qemu"}, true)

	r := newTestReconciler(f)
	ctx := context.Background()
	if err := r.ReconcileOnce(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := f.hosts[h.ID]
	if got.State != store.HostStateAmbiguous {
		t.Fatalf("state = %q, want ambiguous", got.State)
	}
	if got.DesiredProfileID != nil {
		t.Fatalf("ambiguous host got a profile: %v", got.DesiredProfileID)
	}
	if acts := f.actionsFor(h.ID, store.ActionTypeProvision); len(acts) != 0 {
		t.Fatalf("ambiguous host got provision actions: %+v", acts)
	}

	// Break the tie: r2 wins now.
	f.rules[1].Priority = 20
	if err := r.ReconcileOnce(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got = f.hosts[h.ID]
	if got.State == store.HostStateAmbiguous {
		t.Fatalf("host still ambiguous after the tie was broken")
	}
	if got.DesiredProfileID == nil || *got.DesiredProfileID != p2.ID {
		t.Fatalf("desired = %v, want %s", got.DesiredProfileID, p2.ID)
	}
}

func TestReconcilePinnedHostUntouched(t *testing.T) {
	f := newFakeStore()
	prof := f.addProfile("worker")
	f.addRule("lab", 10, `labels["vendor"] == "qemu"`, prof)
	h := f.addHost(store.HostStateInspected, map[string]string{"vendor": "qemu"}, true)
	hh := f.hosts[h.ID]
	hh.Pinned = true
	f.hosts[h.ID] = hh

	r := newTestReconciler(f)
	if err := r.ReconcileOnce(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := f.hosts[h.ID]; got.DesiredProfileID != nil {
		t.Fatalf("pinned host was stamped by rules: %v", got.DesiredProfileID)
	}
}
