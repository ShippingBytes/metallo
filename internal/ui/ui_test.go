package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/api"
	"github.com/shippingbytes/metallo/internal/auth"
	"github.com/shippingbytes/metallo/internal/store"
)

// withAdmin returns r carrying an admin principal, mirroring what the RBAC
// chokepoint injects for an authenticated admin (and for --auth=disabled).
func withAdmin(r *http.Request) *http.Request {
	return r.WithContext(auth.WithPrincipal(r.Context(), &auth.Principal{
		Subject: "admin@metallo.lab", Email: "admin@metallo.lab", Role: auth.RoleAdmin,
	}))
}

// withViewer returns r carrying a viewer principal (read-only — no action
// triggers should render for it).
func withViewer(r *http.Request) *http.Request {
	return r.WithContext(auth.WithPrincipal(r.Context(), &auth.Principal{
		Subject: "viewer@metallo.lab", Email: "viewer@metallo.lab", Role: auth.RoleViewer,
	}))
}

// fakeStore is a minimal in-memory api.Store for exercising template
// rendering end to end (catching runtime template errors that `go build`
// cannot, since html/template only validates a template at Execute time).
type fakeStore struct {
	hosts     map[uuid.UUID]store.Host
	scans     map[uuid.UUID]store.Scan
	snapshots map[uuid.UUID][]store.Snapshot
	profiles  map[uuid.UUID]store.Profile
	rules     map[uuid.UUID]store.Rule
	actions   map[uuid.UUID]store.Action
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		hosts:     map[uuid.UUID]store.Host{},
		scans:     map[uuid.UUID]store.Scan{},
		snapshots: map[uuid.UUID][]store.Snapshot{},
		profiles:  map[uuid.UUID]store.Profile{},
		rules:     map[uuid.UUID]store.Rule{},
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

func (f *fakeStore) CreateScan(ctx context.Context, targets []string) (store.Scan, error) {
	s := store.Scan{ID: uuid.New(), Targets: targets, Status: "running", StartedAt: time.Now()}
	f.scans[s.ID] = s
	return s, nil
}

func (f *fakeStore) FinishScan(ctx context.Context, p store.FinishScanParams) (store.Scan, error) {
	s := f.scans[p.ID]
	s.Status = p.Status
	f.scans[p.ID] = s
	return s, nil
}

func (f *fakeStore) GetScan(ctx context.Context, id uuid.UUID) (store.Scan, error) {
	s, ok := f.scans[id]
	if !ok {
		return store.Scan{}, store.ErrNotFound
	}
	return s, nil
}

func (f *fakeStore) ListScans(ctx context.Context) ([]store.Scan, error) {
	out := make([]store.Scan, 0, len(f.scans))
	for _, s := range f.scans {
		out = append(out, s)
	}
	return out, nil
}

func (f *fakeStore) UpsertHost(ctx context.Context, p store.UpsertHostParams) (store.Host, error) {
	h := store.Host{ID: uuid.New(), Endpoint: p.Endpoint, SystemID: p.SystemID, State: "discovered"}
	f.hosts[h.ID] = h
	return h, nil
}

func (f *fakeStore) FindHostBySystemID(ctx context.Context, systemID string) (store.Host, error) {
	for _, h := range f.hosts {
		if strings.EqualFold(h.SystemID, systemID) {
			return h, nil
		}
	}
	return store.Host{}, store.ErrNotFound
}

func (f *fakeStore) InsertSnapshot(ctx context.Context, p store.InsertSnapshotParams) (store.Snapshot, error) {
	snap := store.Snapshot{ID: uuid.New(), HostID: p.HostID, TakenAt: time.Now(), SchemaVersion: p.SchemaVersion, Manifest: p.Manifest}
	f.snapshots[p.HostID] = append([]store.Snapshot{snap}, f.snapshots[p.HostID]...)
	return snap, nil
}

func (f *fakeStore) UpdateHostFacts(ctx context.Context, p store.UpdateHostFactsParams) (store.Host, error) {
	h := f.hosts[p.ID]
	h.State = "inspected"
	h.CPUArch = p.CPUArch
	h.CPUModel = p.CPUModel
	h.CPUCores = p.CPUCores
	h.MemoryBytes = p.MemoryBytes
	h.DiskCount = p.DiskCount
	h.NICCount = p.NICCount
	h.GPUCount = p.GPUCount
	now := time.Now()
	h.InspectedAt = &now
	f.hosts[p.ID] = h
	return h, nil
}

func (f *fakeStore) ListSnapshotsByHost(ctx context.Context, hostID uuid.UUID) ([]store.Snapshot, error) {
	return f.snapshots[hostID], nil
}

// Phase 1 security methods — unused by the UI itself, present so *fakeStore
// still satisfies api.Store after the interface grew.
func (f *fakeStore) InsertAuditEntry(ctx context.Context, p store.InsertAuditEntryParams) (store.AuditEntry, error) {
	return store.AuditEntry{}, nil
}
func (f *fakeStore) ListAuditEntries(ctx context.Context, limit int) ([]store.AuditEntry, error) {
	return nil, nil
}
func (f *fakeStore) CreateInspectionToken(ctx context.Context, plaintext, createdBy string, ttl time.Duration) (store.InspectionToken, error) {
	return store.InspectionToken{}, nil
}
func (f *fakeStore) ConsumeInspectionToken(ctx context.Context, plaintext string) (store.InspectionToken, error) {
	return store.InspectionToken{}, nil
}

// Phase 3 provisioning methods: profiles/rules in memory (the UI pages
// render them), the rest minimal.
func (f *fakeStore) UpdateHostLabels(ctx context.Context, id uuid.UUID, labels map[string]string) (store.Host, error) {
	h, ok := f.hosts[id]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
	h.Labels = labels
	f.hosts[id] = h
	return h, nil
}
func (f *fakeStore) SetHostPinned(ctx context.Context, id uuid.UUID, pinned bool) (store.Host, error) {
	h, ok := f.hosts[id]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
	h.Pinned = pinned
	f.hosts[id] = h
	return h, nil
}
func (f *fakeStore) SetHostDesiredProfile(ctx context.Context, id uuid.UUID, profileID *uuid.UUID) (store.Host, error) {
	h, ok := f.hosts[id]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
	h.DesiredProfileID = profileID
	f.hosts[id] = h
	return h, nil
}
func (f *fakeStore) GetLatestSnapshot(ctx context.Context, hostID uuid.UUID) (store.Snapshot, error) {
	snaps := f.snapshots[hostID]
	if len(snaps) == 0 {
		return store.Snapshot{}, store.ErrNotFound
	}
	return snaps[0], nil
}
func (f *fakeStore) CreateProfile(ctx context.Context, p store.ProfileParams) (store.Profile, error) {
	prof := store.Profile{ID: uuid.New(), Name: p.Name, ImageURL: p.ImageURL, ImageSHA256: p.ImageSHA256,
		SeedUserData: p.SeedUserData, Description: p.Description, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	f.profiles[prof.ID] = prof
	return prof, nil
}
func (f *fakeStore) GetProfile(ctx context.Context, id uuid.UUID) (store.Profile, error) {
	p, ok := f.profiles[id]
	if !ok {
		return store.Profile{}, store.ErrNotFound
	}
	return p, nil
}
func (f *fakeStore) ListProfiles(ctx context.Context) ([]store.Profile, error) {
	out := make([]store.Profile, 0, len(f.profiles))
	for _, p := range f.profiles {
		out = append(out, p)
	}
	return out, nil
}
func (f *fakeStore) UpdateProfile(ctx context.Context, id uuid.UUID, p store.ProfileParams) (store.Profile, error) {
	prof, ok := f.profiles[id]
	if !ok {
		return store.Profile{}, store.ErrNotFound
	}
	prof.Name, prof.ImageURL, prof.ImageSHA256, prof.SeedUserData, prof.Description =
		p.Name, p.ImageURL, p.ImageSHA256, p.SeedUserData, p.Description
	f.profiles[id] = prof
	return prof, nil
}
func (f *fakeStore) DeleteProfile(ctx context.Context, id uuid.UUID) error {
	if _, ok := f.profiles[id]; !ok {
		return store.ErrNotFound
	}
	delete(f.profiles, id)
	return nil
}
func (f *fakeStore) CreateRule(ctx context.Context, p store.RuleParams) (store.Rule, error) {
	r := store.Rule{ID: uuid.New(), Name: p.Name, Priority: p.Priority, Selector: p.Selector,
		ProfileID: p.ProfileID, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	f.rules[r.ID] = r
	return r, nil
}
func (f *fakeStore) GetRule(ctx context.Context, id uuid.UUID) (store.Rule, error) {
	r, ok := f.rules[id]
	if !ok {
		return store.Rule{}, store.ErrNotFound
	}
	return r, nil
}
func (f *fakeStore) ListRules(ctx context.Context) ([]store.Rule, error) {
	out := make([]store.Rule, 0, len(f.rules))
	for _, r := range f.rules {
		out = append(out, r)
	}
	return out, nil
}
func (f *fakeStore) UpdateRule(ctx context.Context, id uuid.UUID, p store.RuleParams) (store.Rule, error) {
	r, ok := f.rules[id]
	if !ok {
		return store.Rule{}, store.ErrNotFound
	}
	r.Name, r.Priority, r.Selector, r.ProfileID = p.Name, p.Priority, p.Selector, p.ProfileID
	f.rules[id] = r
	return r, nil
}
func (f *fakeStore) DeleteRule(ctx context.Context, id uuid.UUID) error {
	if _, ok := f.rules[id]; !ok {
		return store.ErrNotFound
	}
	delete(f.rules, id)
	return nil
}
func (f *fakeStore) CreateAction(ctx context.Context, p store.CreateActionParams) (store.Action, error) {
	a := store.Action{ID: uuid.New(), HostID: p.HostID, Type: p.Type, Status: store.ActionQueued,
		Steps: []store.ActionStep{}, CreatedBy: p.CreatedBy, CreatedAt: time.Now()}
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
func (f *fakeStore) ListActions(ctx context.Context, limit int) ([]store.Action, error) {
	out := make([]store.Action, 0, len(f.actions))
	for _, a := range f.actions {
		out = append(out, a)
	}
	return out, nil
}
func (f *fakeStore) ListActionsByHost(ctx context.Context, hostID uuid.UUID) ([]store.Action, error) {
	var out []store.Action
	for _, a := range f.actions {
		if a.HostID == hostID {
			out = append(out, a)
		}
	}
	return out, nil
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
func (f *fakeStore) AuthenticateAction(ctx context.Context, id uuid.UUID, plaintext string) (store.Action, error) {
	return store.Action{}, store.ErrActionTokenInvalid
}
func (f *fakeStore) AppendActionStep(ctx context.Context, id uuid.UUID, step, detail string) (store.Action, error) {
	a, ok := f.actions[id]
	if !ok {
		return store.Action{}, store.ErrNotFound
	}
	a.Steps = append(a.Steps, store.ActionStep{At: time.Now(), Step: step, Detail: detail})
	f.actions[id] = a
	return a, nil
}

func TestIndexRendersHostsTableWithFactColumns(t *testing.T) {
	fs := newFakeStore()
	uninspected := uuid.New()
	fs.hosts[uninspected] = store.Host{ID: uninspected, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}

	inspected := uuid.New()
	cpuArch := "x86_64"
	cores := 4
	mem := int64(17179869184)
	disks := 1
	nics := 2
	fs.hosts[inspected] = store.Host{
		ID: inspected, Endpoint: "https://bmc2", SystemID: "sys2", State: "inspected",
		CPUArch: &cpuArch, CPUCores: &cores, MemoryBytes: &mem, DiskCount: &disks, NICCount: &nics,
	}

	h := Handler(api.Config{Store: fs})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "x86_64") {
		t.Errorf("expected inspected host's arch (x86_64) in table, body=%s", body)
	}
	if !strings.Contains(body, "16.0 GiB") {
		t.Errorf("expected humanized memory (16.0 GiB) in table, body=%s", body)
	}
	if !strings.Contains(body, "—") {
		t.Errorf("expected dash for uninspected host's facts, body=%s", body)
	}
	if !strings.Contains(body, "/hosts/"+inspected.String()) {
		t.Errorf("expected a link to the host detail page, body=%s", body)
	}
}

func TestHostDetailFullPage(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	cpuArch := "arm64"
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "inspected", CPUArch: &cpuArch}
	manifest := `{"schema_version":1,"system_uuid":"sys1","facts":{"cpu":{"arch":"arm64"}}}`
	fs.snapshots[id] = []store.Snapshot{
		{ID: uuid.New(), HostID: id, TakenAt: time.Now(), SchemaVersion: 1, Manifest: json.RawMessage(manifest)},
	}

	h := Handler(api.Config{Store: fs})

	req := httptest.NewRequest(http.MethodGet, "/hosts/"+id.String(), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "arm64") {
		t.Errorf("expected CPU arch in detail page, body=%s", body)
	}
	// html/template HTML-escapes the pretty-printed manifest inside <pre>
	// (correct: it renders as literal quotes in a browser, just not in the
	// raw response body), so check for the escaped form.
	if !strings.Contains(body, "system_uuid") || !strings.Contains(body, "&#34;sys1&#34;") {
		t.Errorf("expected pretty-printed manifest in <pre>, body=%s", body)
	}
	if !strings.Contains(body, "<!doctype html>") {
		t.Errorf("full page render should include doctype, body=%s", body)
	}
}

func TestHostDetailHTMXFragmentHasNoDoctype(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	h := Handler(api.Config{Store: fs})

	req := httptest.NewRequest(http.MethodGet, "/hosts/"+id.String(), nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "<!doctype html>") {
		t.Errorf("htmx fragment should not include the full page chrome, body=%s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "No inspection manifest yet") {
		t.Errorf("expected the no-manifest message for a never-inspected host, body=%s", rec.Body.String())
	}
}

func TestHostDetailNotFound(t *testing.T) {
	fs := newFakeStore()
	h := Handler(api.Config{Store: fs})

	req := httptest.NewRequest(http.MethodGet, "/hosts/"+uuid.New().String(), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

// TestProvisioningPagesRender exercises the Phase 3 templates end to end:
// profiles page (with a created profile), rules page (rule + dry-run diff
// panel), and a host detail carrying badges + an action step log — catching
// runtime template errors go build cannot.
func TestProvisioningPagesRender(t *testing.T) {
	fs := newFakeStore()
	h := Handler(api.Config{Store: fs})

	// Create a profile through the form (shared api.CreateProfile path).
	form := "name=gpu-worker&image_url=http%3A%2F%2Fassets%2Fimg.raw.zst&image_sha256=" + strings.Repeat("ab", 32) +
		"&seed_user_data=%23cloud-config%0Ahostname%3A+node-%7B%7B.Host.Serial%7D%7D&description=lab"
	req := httptest.NewRequest(http.MethodPost, "/ui/profiles", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("profile form: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "gpu-worker") {
		t.Fatalf("profiles page should list the new profile, body=%s", rec.Body.String())
	}

	var profID uuid.UUID
	for id := range fs.profiles {
		profID = id
	}

	// Bad selector via the rule form -> 422 with the CEL error rendered.
	form = "name=bad&priority=1&profile_id=" + profID.String() + "&selector=facts.cpu.arch+%3D%3D"
	req = httptest.NewRequest(http.MethodPost, "/ui/rules", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad rule form: status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// Good rule.
	form = "name=lab&priority=10&profile_id=" + profID.String() +
		"&selector=" + "labels%5B%22vendor%22%5D+%3D%3D+%22qemu%22"
	req = httptest.NewRequest(http.MethodPost, "/ui/rules", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("rule form: status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// A host with facts for the dry-run + detail page.
	hostID := uuid.New()
	now := time.Now()
	fs.hosts[hostID] = store.Host{
		ID: hostID, Endpoint: "https://bmc1", SystemID: "sys1", State: "inspected",
		InspectedAt: &now, Pinned: true,
		Labels:           map[string]string{"vendor": "qemu", "arch": "amd64"},
		DesiredProfileID: &profID,
	}
	fs.snapshots[hostID] = []store.Snapshot{{ID: uuid.New(), HostID: hostID, Manifest: []byte(`{
		"schema_version":1,"system_uuid":"sys1",
		"facts":{"system":{"manufacturer":"QEMU","product":"q35","serial":"s1"},
		"cpu":{"arch":"amd64","model":"x","sockets":1,"cores":1,"threads":1},
		"memory":{"total_bytes":1073741824},"disks":[],"nics":[]}}`)}}

	// Dry-run panel renders.
	req = httptest.NewRequest(http.MethodPost, "/ui/rules/dry-run", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "unchanged") {
		t.Fatalf("dry-run panel missing counts, body=%s", rec.Body.String())
	}

	// Host detail: badges + action step log.
	a, _ := fs.CreateAction(context.Background(), store.CreateActionParams{HostID: hostID, Type: "provision", CreatedBy: "reconciler"})
	_, _ = fs.AppendActionStep(context.Background(), a.ID, "report:step:write-image", "disk=/dev/sda")
	req = httptest.NewRequest(http.MethodGet, "/hosts/"+hostID.String(), nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("host detail: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"pinned", "desired: gpu-worker", "vendor=qemu", "report:step:write-image"} {
		if !strings.Contains(body, want) {
			t.Fatalf("host detail missing %q, body=%s", want, body)
		}
	}
}

// TestHostDetailReInspectButtonForAdmin asserts the host detail page shows a
// Re-inspect trigger for an admin on a stuck (discovered) host, and that the
// actions section self-polls while an action is in flight.
func TestHostDetailReInspectButtonForAdmin(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodGet, "/hosts/"+id.String(), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "Re-inspect") {
		t.Errorf("admin should see a Re-inspect button on a discovered host, body=%s", body)
	}
	if !strings.Contains(body, `hx-post="/ui/hosts/`+id.String()+`/actions"`) {
		t.Errorf("expected hx-post action trigger, body=%s", body)
	}
}

// TestHostDetailRunningActionStepsOpen asserts an in-flight action's step log
// defaults to open (so an operator can watch steps live) and carries a stable
// id for the open-state-preserving script to key off across htmx swaps.
func TestHostDetailRunningActionStepsOpen(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	aid := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	fs.actions[aid] = store.Action{
		ID: aid, HostID: id, Type: store.ActionTypeInspect, Status: store.ActionRunning,
		Steps: []store.ActionStep{{At: time.Now(), Step: "bmc-boot", Detail: "vmedia inserted"}},
	}
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodGet, "/hosts/"+id.String(), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, `<details class="steps" id="steps-`+aid.String()+`" open>`) {
		t.Errorf("expected the running action's steps <details> to be open with a stable id, body=%s", body)
	}
}

// TestHostDetailNoReInspectButtonForViewer asserts viewers get no trigger.
func TestHostDetailNoReInspectButtonForViewer(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	h := Handler(api.Config{Store: fs})

	req := withViewer(httptest.NewRequest(http.MethodGet, "/hosts/"+id.String(), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if strings.Contains(rec.Body.String(), "Re-inspect") {
		t.Errorf("viewer should not see a Re-inspect button, body=%s", rec.Body.String())
	}
}

// TestCreateHostActionEnqueuesInspect asserts the UI trigger enqueues an
// inspect action and returns the actions partial with the new queued action
// at the top and self-polling on.
func TestCreateHostActionEnqueuesInspect(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	h := Handler(api.Config{Store: fs})

	form := url.Values{"type": {"inspect"}}
	req := withAdmin(httptest.NewRequest(http.MethodPost, "/ui/hosts/"+id.String()+"/actions", strings.NewReader(form.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "inspect") || !strings.Contains(body, "queued") {
		t.Errorf("expected a queued inspect action in the partial, body=%s", body)
	}
	if !strings.Contains(body, `hx-trigger="every 2s"`) {
		t.Errorf("expected the actions section to self-poll while an action is in flight, body=%s", body)
	}
	// The action was actually created in the store.
	acts, _ := fs.ListActionsByHost(context.Background(), id)
	if len(acts) != 1 || acts[0].Type != store.ActionTypeInspect {
		t.Fatalf("expected one inspect action created, got %+v", acts)
	}
	if acts[0].CreatedBy != "admin@metallo.lab" {
		t.Errorf("CreatedBy = %q, want the admin principal name", acts[0].CreatedBy)
	}
}

// TestCreateHostActionConflictWhenActive asserts a second trigger while an
// action is in flight is rejected with 409 and an inline error.
func TestCreateHostActionConflictWhenActive(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	fs.actions[uuid.New()] = store.Action{HostID: id, Type: store.ActionTypeInspect, Status: store.ActionRunning}
	h := Handler(api.Config{Store: fs})

	form := url.Values{"type": {"inspect"}}
	req := withAdmin(httptest.NewRequest(http.MethodPost, "/ui/hosts/"+id.String()+"/actions", strings.NewReader(form.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "already has an action") {
		t.Errorf("expected inline conflict error, body=%s", rec.Body.String())
	}
}

// TestHostsTableRowReInspectButton asserts a stuck row on the hosts table
// shows a Re-inspect button for an admin.
func TestHostsTableRowReInspectButton(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodGet, "/partials/hosts", nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "Re-inspect") {
		t.Errorf("expected a Re-inspect button on a discovered row, body=%s", body)
	}
	if !strings.Contains(body, `id="host-`+id.String()+`"`) {
		t.Errorf("expected the row to carry an id for the hx-target, body=%s", body)
	}
}

// TestHostsTableRowRunningIndicator asserts a host with an in-flight action
// renders "inspect running" (and no trigger button) on the table.
func TestHostsTableRowRunningIndicator(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	fs.actions[uuid.New()] = store.Action{HostID: id, Type: store.ActionTypeInspect, Status: store.ActionRunning}
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodGet, "/partials/hosts", nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "inspect running") {
		t.Errorf("expected an 'inspect running' indicator on an in-flight row, body=%s", body)
	}
	if strings.Contains(body, "Re-inspect") {
		t.Errorf("in-flight row must not show the trigger button, body=%s", body)
	}
}

// TestCreateHostActionRowView asserts the per-row trigger (?view=row) returns
// a single <tr> showing "inspect running".
func TestCreateHostActionRowView(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	h := Handler(api.Config{Store: fs})

	form := url.Values{"type": {"inspect"}}
	req := withAdmin(httptest.NewRequest(http.MethodPost, "/ui/hosts/"+id.String()+"/actions?view=row", strings.NewReader(form.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.HasPrefix(strings.TrimSpace(body), "<tr") {
		t.Errorf("expected a <tr> fragment for view=row, body=%s", body)
	}
	if !strings.Contains(body, "inspect running") {
		t.Errorf("expected the row to flip to 'inspect running', body=%s", body)
	}
}

// seedProfile inserts a valid profile into the fake store and returns its id.
func seedProfile(t *testing.T, fs *fakeStore) uuid.UUID {
	t.Helper()
	id := uuid.New()
	fs.profiles[id] = store.Profile{
		ID: id, Name: "gpu-worker", ImageURL: "http://assets/img.raw.zst",
		ImageSHA256: strings.Repeat("ab", 32), Description: "lab",
	}
	return id
}

func TestProfilesPageEditDeleteButtonsForAdmin(t *testing.T) {
	fs := newFakeStore()
	pid := seedProfile(t, fs)
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodGet, "/profiles", nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, ">Edit<") || !strings.Contains(body, `hx-delete="/ui/profiles/`+pid.String()+`"`) {
		t.Errorf("admin should see Edit + Delete buttons, body=%s", body)
	}
}

func TestProfilesPageNoButtonsForViewer(t *testing.T) {
	fs := newFakeStore()
	seedProfile(t, fs)
	h := Handler(api.Config{Store: fs})

	req := withViewer(httptest.NewRequest(http.MethodGet, "/profiles", nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if strings.Contains(rec.Body.String(), ">Edit<") || strings.Contains(rec.Body.String(), ">Delete<") {
		t.Errorf("viewer should not see Edit/Delete buttons, body=%s", rec.Body.String())
	}
}

func TestEditProfileFormPreFilled(t *testing.T) {
	fs := newFakeStore()
	pid := seedProfile(t, fs)
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodGet, "/ui/profiles/"+pid.String()+"/edit", nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.HasPrefix(strings.TrimSpace(body), "<tr") {
		t.Errorf("expected a <tr> edit-form fragment, body=%s", body)
	}
	if !strings.Contains(body, `value="gpu-worker"`) || !strings.Contains(body, `hx-post="/ui/profiles/`+pid.String()+`"`) {
		t.Errorf("expected a pre-filled edit form posting to /ui/profiles/{id}, body=%s", body)
	}
}

func TestUpdateProfileSavesAndReRenders(t *testing.T) {
	fs := newFakeStore()
	pid := seedProfile(t, fs)
	h := Handler(api.Config{Store: fs})

	form := url.Values{
		"name": {"gpu-worker-v2"}, "image_url": {"http://assets/img.raw.zst"},
		"image_sha256": {strings.Repeat("ab", 32)}, "description": {"lab"},
	}
	req := withAdmin(httptest.NewRequest(http.MethodPost, "/ui/profiles/"+pid.String(), strings.NewReader(form.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := fs.profiles[pid].Name; got != "gpu-worker-v2" {
		t.Errorf("profile name = %q, want gpu-worker-v2", got)
	}
	if !strings.Contains(rec.Body.String(), "gpu-worker-v2") {
		t.Errorf("re-rendered list should show the new name, body=%s", rec.Body.String())
	}
}

func TestUpdateProfileValidationReRendersForm(t *testing.T) {
	fs := newFakeStore()
	pid := seedProfile(t, fs)
	h := Handler(api.Config{Store: fs})

	form := url.Values{"name": {""}, "image_url": {"http://assets/img.raw.zst"}, "image_sha256": {strings.Repeat("ab", 32)}}
	req := withAdmin(httptest.NewRequest(http.MethodPost, "/ui/profiles/"+pid.String(), strings.NewReader(form.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "name is required") {
		t.Errorf("expected validation error in the re-rendered edit form, body=%s", rec.Body.String())
	}
	if got := fs.profiles[pid].Name; got != "gpu-worker" {
		t.Errorf("store must be unchanged on validation failure, name=%q", got)
	}
}

func TestDeleteProfileRemovesAndReRenders(t *testing.T) {
	fs := newFakeStore()
	pid := seedProfile(t, fs)
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodDelete, "/ui/profiles/"+pid.String(), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := fs.profiles[pid]; ok {
		t.Errorf("profile should be deleted from the store")
	}
	if !strings.Contains(rec.Body.String(), "0 profile(s)") {
		t.Errorf("re-rendered list should show 0 profiles after delete, body=%s", rec.Body.String())
	}
}

// --- delete host (UI) ---

func TestHostDetailDeleteButtonForAdmin(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodGet, "/hosts/"+id.String(), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "Danger zone") || !strings.Contains(body, `hx-delete="/ui/hosts/`+id.String()+`"`) {
		t.Errorf("admin should see a Danger zone delete button, body=%s", body)
	}
}

func TestHostDetailNoDangerZoneForViewer(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	h := Handler(api.Config{Store: fs})

	req := withViewer(httptest.NewRequest(http.MethodGet, "/hosts/"+id.String(), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if strings.Contains(rec.Body.String(), "Danger zone") {
		t.Errorf("viewer should not see the danger zone, body=%s", rec.Body.String())
	}
}

func TestDeleteHostUIRedirects(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodDelete, "/ui/hosts/"+id.String(), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("HX-Redirect"); got != "/" {
		t.Errorf("HX-Redirect = %q, want /", got)
	}
	if _, ok := fs.hosts[id]; ok {
		t.Errorf("host should be deleted from the store")
	}
}

func TestDeleteHostUIBusyRefuses(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	fs.actions[uuid.New()] = store.Action{HostID: id, Type: store.ActionTypeInspect, Status: store.ActionRunning}
	h := Handler(api.Config{Store: fs})

	req := withAdmin(httptest.NewRequest(http.MethodDelete, "/ui/hosts/"+id.String(), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "action queued or running") {
		t.Errorf("expected inline busy error, body=%s", rec.Body.String())
	}
	if _, ok := fs.hosts[id]; !ok {
		t.Errorf("host must NOT be deleted while an action is in flight")
	}
}

func TestDeleteHostUINotFound(t *testing.T) {
	h := Handler(api.Config{Store: newFakeStore()})

	req := withAdmin(httptest.NewRequest(http.MethodDelete, "/ui/hosts/"+uuid.New().String(), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body=%s", rec.Code, rec.Body.String())
	}
}
