package api

// Phase 3 handler tests: profiles/rules CRUD validation (CEL compile
// errors -> 400), the rules dry-run, host action triggers, label patches,
// and the provisioning report endpoint. The fakeStore struct itself is
// declared in hosts_scans_test.go; its Phase 3 methods live here.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/actions"
	"github.com/shippingbytes/metallo/internal/store"
)

// --- fakeStore: Phase 3 methods ---

func (f *fakeStore) UpdateHostLabels(ctx context.Context, id uuid.UUID, labels map[string]string) (store.Host, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.hosts[id]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
	h.Labels = labels
	f.hosts[id] = h
	return h, nil
}

func (f *fakeStore) SetHostPinned(ctx context.Context, id uuid.UUID, pinned bool) (store.Host, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.hosts[id]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
	h.Pinned = pinned
	f.hosts[id] = h
	return h, nil
}

func (f *fakeStore) SetHostDesiredProfile(ctx context.Context, id uuid.UUID, profileID *uuid.UUID) (store.Host, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.hosts[id]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
	h.DesiredProfileID = profileID
	f.hosts[id] = h
	return h, nil
}

func (f *fakeStore) GetLatestSnapshot(ctx context.Context, hostID uuid.UUID) (store.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	snaps := f.snapshots[hostID]
	if len(snaps) == 0 {
		return store.Snapshot{}, store.ErrNotFound
	}
	return snaps[0], nil
}

func (f *fakeStore) CreateProfile(ctx context.Context, p store.ProfileParams) (store.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prof := store.Profile{
		ID: uuid.New(), Name: p.Name, ImageURL: p.ImageURL, ImageSHA256: p.ImageSHA256,
		SeedUserData: p.SeedUserData, Description: p.Description,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	f.profiles[prof.ID] = prof
	return prof, nil
}

func (f *fakeStore) GetProfile(ctx context.Context, id uuid.UUID) (store.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.profiles[id]
	if !ok {
		return store.Profile{}, store.ErrNotFound
	}
	return p, nil
}

func (f *fakeStore) ListProfiles(ctx context.Context) ([]store.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.Profile, 0, len(f.profiles))
	for _, p := range f.profiles {
		out = append(out, p)
	}
	return out, nil
}

func (f *fakeStore) UpdateProfile(ctx context.Context, id uuid.UUID, p store.ProfileParams) (store.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prof, ok := f.profiles[id]
	if !ok {
		return store.Profile{}, store.ErrNotFound
	}
	prof.Name, prof.ImageURL, prof.ImageSHA256 = p.Name, p.ImageURL, p.ImageSHA256
	prof.SeedUserData, prof.Description = p.SeedUserData, p.Description
	prof.UpdatedAt = time.Now()
	f.profiles[id] = prof
	return prof, nil
}

func (f *fakeStore) DeleteProfile(ctx context.Context, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.profiles[id]; !ok {
		return store.ErrNotFound
	}
	delete(f.profiles, id)
	return nil
}

func (f *fakeStore) CreateRule(ctx context.Context, p store.RuleParams) (store.Rule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := store.Rule{
		ID: uuid.New(), Name: p.Name, Priority: p.Priority, Selector: p.Selector,
		ProfileID: p.ProfileID, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	f.rules[r.ID] = r
	return r, nil
}

func (f *fakeStore) GetRule(ctx context.Context, id uuid.UUID) (store.Rule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rules[id]
	if !ok {
		return store.Rule{}, store.ErrNotFound
	}
	return r, nil
}

func (f *fakeStore) ListRules(ctx context.Context) ([]store.Rule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.Rule, 0, len(f.rules))
	for _, r := range f.rules {
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeStore) UpdateRule(ctx context.Context, id uuid.UUID, p store.RuleParams) (store.Rule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rules[id]
	if !ok {
		return store.Rule{}, store.ErrNotFound
	}
	r.Name, r.Priority, r.Selector, r.ProfileID = p.Name, p.Priority, p.Selector, p.ProfileID
	r.UpdatedAt = time.Now()
	f.rules[id] = r
	return r, nil
}

func (f *fakeStore) DeleteRule(ctx context.Context, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.rules[id]; !ok {
		return store.ErrNotFound
	}
	delete(f.rules, id)
	return nil
}

func (f *fakeStore) CreateAction(ctx context.Context, p store.CreateActionParams) (store.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := store.Action{
		ID: uuid.New(), HostID: p.HostID, Type: p.Type, Status: store.ActionQueued,
		Steps: []store.ActionStep{}, CreatedBy: p.CreatedBy, CreatedAt: time.Now(),
	}
	f.actions[a.ID] = a
	if p.TokenPlaintext != "" {
		f.actionTokens[a.ID] = p.TokenPlaintext
	}
	return a, nil
}

func (f *fakeStore) GetAction(ctx context.Context, id uuid.UUID) (store.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.actions[id]
	if !ok {
		return store.Action{}, store.ErrNotFound
	}
	return a, nil
}

func (f *fakeStore) ListActions(ctx context.Context, limit int) ([]store.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.Action, 0, len(f.actions))
	for _, a := range f.actions {
		out = append(out, a)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) ListActionsByHost(ctx context.Context, hostID uuid.UUID) ([]store.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.Action
	for _, a := range f.actions {
		if a.HostID == hostID {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *fakeStore) CountActiveActionsByHost(ctx context.Context, hostID uuid.UUID) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, a := range f.actions {
		if a.HostID == hostID && (a.Status == store.ActionQueued || a.Status == store.ActionRunning) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ActiveActionHostIDs(ctx context.Context) (map[uuid.UUID]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[uuid.UUID]bool{}
	for _, a := range f.actions {
		if a.Status == store.ActionQueued || a.Status == store.ActionRunning {
			out[a.HostID] = true
		}
	}
	return out, nil
}

func (f *fakeStore) AuthenticateAction(ctx context.Context, id uuid.UUID, plaintext string) (store.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.actions[id]
	if !ok || plaintext == "" || f.actionTokens[id] != plaintext {
		return store.Action{}, store.ErrActionTokenInvalid
	}
	return a, nil
}

func (f *fakeStore) AppendActionStep(ctx context.Context, id uuid.UUID, step, detail string) (store.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.actions[id]
	if !ok {
		return store.Action{}, store.ErrNotFound
	}
	a.Steps = append(a.Steps, store.ActionStep{At: time.Now(), Step: step, Detail: detail})
	f.actions[id] = a
	return a, nil
}

// --- tests ---

func postJSON(t *testing.T, r http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshaling body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func mustCreateProfile(t *testing.T, r http.Handler) store.Profile {
	t.Helper()
	rec := postJSON(t, r, "/api/v1/profiles", map[string]string{
		"name":           "ubuntu-worker",
		"image_url":      "http://assets.lab/img.raw.zst",
		"image_sha256":   strings.Repeat("ab", 32),
		"seed_user_data": "#cloud-config\nhostname: node-{{.Host.Serial}}\n",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create profile: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var p store.Profile
	if err := json.NewDecoder(rec.Body).Decode(&p); err != nil {
		t.Fatalf("decoding profile: %v", err)
	}
	return p
}

func TestProfileCreateValidation(t *testing.T) {
	r := Router(Config{Store: newFakeStore()})

	// Bad sha256.
	rec := postJSON(t, r, "/api/v1/profiles", map[string]string{
		"name": "x", "image_url": "http://x/i.zst", "image_sha256": "nothex",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad sha: status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// Bad seed template.
	rec = postJSON(t, r, "/api/v1/profiles", map[string]string{
		"name": "x", "image_url": "http://x/i.zst", "image_sha256": strings.Repeat("a", 64),
		"seed_user_data": "{{.Host.Serial", // unclosed action
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad template: status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// Good.
	rec = postJSON(t, r, "/api/v1/profiles", map[string]string{
		"name": "x", "image_url": "http://x/i.zst", "image_sha256": strings.Repeat("a", 64),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("good profile: status = %d, body=%s", rec.Code, rec.Body.String())
	}
}

func TestRuleCreateCompileValidation(t *testing.T) {
	r := Router(Config{Store: newFakeStore()})
	prof := mustCreateProfile(t, r)

	// A selector that does not compile must 400 and carry the CEL error.
	rec := postJSON(t, r, "/api/v1/rules", map[string]any{
		"name": "bad", "priority": 1, "profile_id": prof.ID.String(),
		"selector": "facts.cpu.arch ==", // syntax error
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad selector: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "compil") && !strings.Contains(rec.Body.String(), "Syntax") && !strings.Contains(rec.Body.String(), "syntax") {
		t.Fatalf("expected a CEL diagnostic in the 400 body, got: %s", rec.Body.String())
	}

	// Non-bool selectors are rejected too.
	rec = postJSON(t, r, "/api/v1/rules", map[string]any{
		"name": "nonbool", "priority": 1, "profile_id": prof.ID.String(),
		"selector": `labels["team"]`,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-bool selector: status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// A rule against a missing profile 400s.
	rec = postJSON(t, r, "/api/v1/rules", map[string]any{
		"name": "orphan", "priority": 1, "profile_id": uuid.NewString(),
		"selector": `facts.cpu.arch == "amd64"`,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("orphan rule: status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// Good rule (real CEL over the contract vocabulary).
	rec = postJSON(t, r, "/api/v1/rules", map[string]any{
		"name": "good", "priority": 10, "profile_id": prof.ID.String(),
		"selector": `labels["vendor"] == "qemu" && facts.memory.total_bytes >= MiB(512)`,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("good rule: status = %d, body=%s", rec.Code, rec.Body.String())
	}
}

func TestRulesDryRun(t *testing.T) {
	fs := newFakeStore()
	r := Router(Config{Store: fs})
	prof := mustCreateProfile(t, r)

	// One inspected host with facts + labels and no assigned profile.
	hostID := uuid.New()
	now := time.Now()
	fs.hosts[hostID] = store.Host{
		ID: hostID, Endpoint: "http://bmc", SystemID: "sys-1", State: "inspected",
		InspectedAt: &now, Labels: map[string]string{"vendor": "qemu", "arch": "amd64"},
	}
	manifest := []byte(`{"schema_version":1,"system_uuid":"sys-1","facts":{
		"system":{"manufacturer":"QEMU","product":"pc-q35","serial":"s1"},
		"cpu":{"arch":"amd64","model":"EPYC","sockets":1,"cores":1,"threads":1},
		"memory":{"total_bytes":1073741824},"disks":[],"nics":[]}}`)
	fs.snapshots[hostID] = []store.Snapshot{{ID: uuid.New(), HostID: hostID, Manifest: manifest}}

	rec := postJSON(t, r, "/api/v1/rules", map[string]any{
		"name": "lab", "priority": 5, "profile_id": prof.ID.String(),
		"selector": `labels["vendor"] == "qemu"`,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("rule: status = %d, body=%s", rec.Code, rec.Body.String())
	}

	rec = postJSON(t, r, "/api/v1/rules/dry-run", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("dry-run: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var res actions.DryRunResult
	if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
		t.Fatalf("decoding dry-run: %v", err)
	}
	if len(res.WouldAssign) != 1 || res.WouldAssign[0].NewProfile != prof.ID.String() {
		t.Fatalf("expected 1 would-assign to %s, got %+v", prof.ID, res)
	}
}

func TestHostActionTriggers(t *testing.T) {
	fs := newFakeStore()
	r := Router(Config{Store: fs})
	prof := mustCreateProfile(t, r)

	now := time.Now()
	hostID := uuid.New()
	fs.hosts[hostID] = store.Host{ID: hostID, SystemID: "sys-1", State: "provisioned", InspectedAt: &now,
		DesiredProfileID: &prof.ID}

	// provision on a provisioned host is refused (409) — reprovision is the
	// explicit confirmation word (docs/02 §2).
	rec := postJSON(t, r, "/api/v1/hosts/"+hostID.String()+"/actions", map[string]string{"type": "provision"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("provision on provisioned: status = %d, body=%s", rec.Code, rec.Body.String())
	}

	rec = postJSON(t, r, "/api/v1/hosts/"+hostID.String()+"/actions", map[string]string{"type": "reprovision"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("reprovision: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var a store.Action
	if err := json.NewDecoder(rec.Body).Decode(&a); err != nil {
		t.Fatalf("decoding action: %v", err)
	}
	if a.Type != store.ActionTypeProvision || a.Status != store.ActionQueued {
		t.Fatalf("action = %+v, want queued provision", a)
	}

	// While it is queued, further triggers 409.
	rec = postJSON(t, r, "/api/v1/hosts/"+hostID.String()+"/actions", map[string]string{"type": "inspect"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("second action while active: status = %d, body=%s", rec.Code, rec.Body.String())
	}
}

func TestPatchHostLabelsReservedKeys(t *testing.T) {
	fs := newFakeStore()
	r := Router(Config{Store: fs})
	hostID := uuid.New()
	fs.hosts[hostID] = store.Host{ID: hostID, SystemID: "sys-1",
		Labels: map[string]string{"vendor": "qemu", "team": "old"}}

	patch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/hosts/"+hostID.String()+"/labels", strings.NewReader(body))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Reserved (auto-derived) keys are system-owned: writes are rejected.
	rec := patch(`{"labels":{"vendor":"me"}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("reserved key: status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// User keys merge; null deletes.
	rec = patch(`{"labels":{"team":"ml","rack":"b12"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("merge: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rec = patch(`{"labels":{"rack":null}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: status = %d, body=%s", rec.Code, rec.Body.String())
	}
	got := fs.hosts[hostID].Labels
	if got["team"] != "ml" || got["vendor"] != "qemu" {
		t.Fatalf("labels = %v, want team=ml and vendor preserved", got)
	}
	if _, ok := got["rack"]; ok {
		t.Fatalf("labels = %v, rack should be deleted", got)
	}
}

func TestProvisionReportEndpoint(t *testing.T) {
	fs := newFakeStore()
	r := Router(Config{Store: fs})

	hostID := uuid.New()
	fs.hosts[hostID] = store.Host{ID: hostID, SystemID: "sys-1"}
	a, err := fs.CreateAction(context.Background(), store.CreateActionParams{
		HostID: hostID, Type: store.ActionTypeProvision, CreatedBy: "test", TokenPlaintext: "sekrit",
	})
	if err != nil {
		t.Fatalf("creating action: %v", err)
	}

	report := func(token string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/provisions/"+a.ID.String()+"/status", strings.NewReader(body))
		if token != "" {
			req.Header.Set("X-Metallo-Token", token)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Missing / wrong token -> 401 (contract: token-authed report endpoint).
	if rec := report("", `{"schema_version":1,"phase":"start"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d", rec.Code)
	}
	if rec := report("wrong", `{"schema_version":1,"phase":"start"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: status = %d", rec.Code)
	}

	// Contract sequence lands as report:* steps on the action.
	seq := []string{
		`{"schema_version":1,"system_uuid":"sys-1","phase":"start","message":"provisioning started"}`,
		`{"schema_version":1,"system_uuid":"sys-1","phase":"step","step":"write-image","target_disk":"/dev/sda","bytes_written":42}`,
		`{"schema_version":1,"system_uuid":"sys-1","phase":"success","message":"done","image_sha256":"deadbeef"}`,
	}
	for _, b := range seq {
		if rec := report("sekrit", b); rec.Code != http.StatusOK {
			t.Fatalf("report %s: status = %d, body=%s", b, rec.Code, rec.Body.String())
		}
	}
	// Wrong schema_version -> 400.
	if rec := report("sekrit", `{"schema_version":9,"phase":"step"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad schema: status = %d", rec.Code)
	}

	got, _ := fs.GetAction(context.Background(), a.ID)
	if len(got.Steps) != 3 {
		t.Fatalf("steps = %+v, want 3", got.Steps)
	}
	if got.Steps[0].Step != "report:start" ||
		got.Steps[1].Step != "report:step:write-image" ||
		got.Steps[2].Step != actions.StepReportSuccess {
		t.Fatalf("step names = %v %v %v", got.Steps[0].Step, got.Steps[1].Step, got.Steps[2].Step)
	}
	if !strings.Contains(got.Steps[1].Detail, "disk=/dev/sda") {
		t.Fatalf("step detail = %q, want target disk", got.Steps[1].Detail)
	}
}
