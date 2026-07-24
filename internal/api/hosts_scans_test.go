package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

// fakeStore is an in-memory Store for handler tests — no Postgres needed.
// The Phase 3 (profiles/rules/actions) methods live in provisioning_test.go.
type fakeStore struct {
	mu        sync.Mutex
	hosts     map[uuid.UUID]store.Host
	scans     map[uuid.UUID]store.Scan
	snapshots map[uuid.UUID][]store.Snapshot // by host ID
	audit     []store.AuditEntry
	profiles  map[uuid.UUID]store.Profile
	rules     map[uuid.UUID]store.Rule
	actions   map[uuid.UUID]store.Action
	// actionTokens maps action ID -> plaintext boot token (the fake skips
	// hashing; AuthenticateAction just compares).
	actionTokens map[uuid.UUID]string

	listHostsErr error
	getHostErr   error
	createScanFn func(targets []string) (store.Scan, error)

	findHostBySystemIDErr error
	insertSnapshotErr     error
	updateHostFactsErr    error
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		hosts:        map[uuid.UUID]store.Host{},
		scans:        map[uuid.UUID]store.Scan{},
		snapshots:    map[uuid.UUID][]store.Snapshot{},
		profiles:     map[uuid.UUID]store.Profile{},
		rules:        map[uuid.UUID]store.Rule{},
		actions:      map[uuid.UUID]store.Action{},
		actionTokens: map[uuid.UUID]string{},
	}
}

func (f *fakeStore) InsertAuditEntry(ctx context.Context, p store.InsertAuditEntryParams) (store.AuditEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := store.AuditEntry{
		ID:        uuid.New(),
		At:        time.Now(),
		Principal: p.Principal,
		Role:      p.Role,
		Method:    p.Method,
		Path:      p.Path,
		Status:    p.Status,
		Detail:    p.Detail,
	}
	f.audit = append([]store.AuditEntry{e}, f.audit...) // newest first
	return e, nil
}

func (f *fakeStore) ListAuditEntries(ctx context.Context, limit int) ([]store.AuditEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit > len(f.audit) {
		limit = len(f.audit)
	}
	return append([]store.AuditEntry(nil), f.audit[:limit]...), nil
}

func (f *fakeStore) CreateInspectionToken(ctx context.Context, plaintext, createdBy string, ttl time.Duration) (store.InspectionToken, error) {
	return store.InspectionToken{ID: uuid.New(), CreatedBy: createdBy, ExpiresAt: time.Now().Add(ttl)}, nil
}

func (f *fakeStore) ConsumeInspectionToken(ctx context.Context, plaintext string) (store.InspectionToken, error) {
	return store.InspectionToken{ID: uuid.New()}, nil
}

func (f *fakeStore) UpsertHost(ctx context.Context, p store.UpsertHostParams) (store.Host, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := store.Host{ID: uuid.New(), Endpoint: p.Endpoint, SystemID: p.SystemID, State: "discovered"}
	f.hosts[h.ID] = h
	return h, nil
}

func (f *fakeStore) FindHostBySystemID(ctx context.Context, systemID string) (store.Host, error) {
	if f.findHostBySystemIDErr != nil {
		return store.Host{}, f.findHostBySystemIDErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.hosts {
		if strings.EqualFold(h.SystemID, systemID) {
			return h, nil
		}
	}
	return store.Host{}, store.ErrNotFound
}

func (f *fakeStore) InsertSnapshot(ctx context.Context, p store.InsertSnapshotParams) (store.Snapshot, error) {
	if f.insertSnapshotErr != nil {
		return store.Snapshot{}, f.insertSnapshotErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	snap := store.Snapshot{
		ID:            uuid.New(),
		HostID:        p.HostID,
		TakenAt:       time.Now(),
		SchemaVersion: p.SchemaVersion,
		Manifest:      p.Manifest,
	}
	f.snapshots[p.HostID] = append([]store.Snapshot{snap}, f.snapshots[p.HostID]...) // newest first
	return snap, nil
}

func (f *fakeStore) UpdateHostFacts(ctx context.Context, p store.UpdateHostFactsParams) (store.Host, error) {
	if f.updateHostFactsErr != nil {
		return store.Host{}, f.updateHostFactsErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.hosts[p.ID]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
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
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.Snapshot(nil), f.snapshots[hostID]...), nil
}

func (f *fakeStore) ListHosts(ctx context.Context) ([]store.Host, error) {
	if f.listHostsErr != nil {
		return nil, f.listHostsErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.Host, 0, len(f.hosts))
	for _, h := range f.hosts {
		out = append(out, h)
	}
	return out, nil
}

func (f *fakeStore) GetHost(ctx context.Context, id uuid.UUID) (store.Host, error) {
	if f.getHostErr != nil {
		return store.Host{}, f.getHostErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.hosts[id]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
	return h, nil
}

func (f *fakeStore) DeleteHost(ctx context.Context, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.hosts[id]; !ok {
		return store.ErrNotFound
	}
	delete(f.hosts, id)
	return nil
}

func (f *fakeStore) CreateScan(ctx context.Context, targets []string) (store.Scan, error) {
	if f.createScanFn != nil {
		return f.createScanFn(targets)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := store.Scan{ID: uuid.New(), Targets: targets, Status: "running", StartedAt: time.Now()}
	f.scans[s.ID] = s
	return s, nil
}

func (f *fakeStore) FinishScan(ctx context.Context, p store.FinishScanParams) (store.Scan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.scans[p.ID]
	if !ok {
		return store.Scan{}, store.ErrNotFound
	}
	s.Status = p.Status
	s.FoundEndpoints = p.FoundEndpoints
	s.FoundSystems = p.FoundSystems
	s.Error = p.Error
	now := time.Now()
	s.FinishedAt = &now
	f.scans[p.ID] = s
	return s, nil
}

func (f *fakeStore) GetScan(ctx context.Context, id uuid.UUID) (store.Scan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.scans[id]
	if !ok {
		return store.Scan{}, store.ErrNotFound
	}
	return s, nil
}

func (f *fakeStore) ListScans(ctx context.Context) ([]store.Scan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.Scan, 0, len(f.scans))
	for _, s := range f.scans {
		out = append(out, s)
	}
	return out, nil
}

// fakeRunner records the last Run call and lets tests control the error and
// synchronize on completion.
type fakeRunner struct {
	mu       sync.Mutex
	done     chan struct{}
	err      error
	gotCreds []Credential
}

func newFakeRunner(err error) *fakeRunner {
	return &fakeRunner{done: make(chan struct{}), err: err}
}

func (f *fakeRunner) Run(ctx context.Context, scanID uuid.UUID, targets []string, creds []Credential) error {
	f.mu.Lock()
	f.gotCreds = creds
	f.mu.Unlock()
	close(f.done)
	return f.err
}

func TestListHostsEmpty(t *testing.T) {
	cfg := Config{Store: newFakeStore()}
	r := Router(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var got []store.Host
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty list, got %v", got)
	}
}

func TestListHostsStoreNotWired(t *testing.T) {
	r := Router(Config{})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	assertErrorBody(t, rec.Body.Bytes(), "store not wired")
}

func TestGetHostNotFound(t *testing.T) {
	cfg := Config{Store: newFakeStore()}
	r := Router(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts/"+uuid.New().String(), nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}

func TestGetHostInvalidID(t *testing.T) {
	cfg := Config{Store: newFakeStore()}
	r := Router(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts/not-a-uuid", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
}

func TestGetHostFound(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "1", State: "discovered"}
	r := Router(Config{Store: fs})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts/"+id.String(), nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var got store.Host
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if got.ID != id || got.Endpoint != "https://bmc1" {
		t.Fatalf("unexpected host: %+v", got)
	}
}

func TestDeleteHostRemovesRow(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "1", State: "discovered"}
	r := Router(Config{Store: fs})

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/hosts/"+id.String(), nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204, body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := fs.hosts[id]; ok {
		t.Errorf("host should be deleted from the store")
	}
}

func TestDeleteHostRefusesInFlightAction(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.hosts[id] = store.Host{ID: id, Endpoint: "https://bmc1", SystemID: "1", State: "discovered"}
	fs.actions[uuid.New()] = store.Action{HostID: id, Type: store.ActionTypeInspect, Status: store.ActionRunning}
	r := Router(Config{Store: fs})

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/hosts/"+id.String(), nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := fs.hosts[id]; !ok {
		t.Errorf("host must NOT be deleted while an action is in flight")
	}
}

func TestDeleteHostNotFound(t *testing.T) {
	r := Router(Config{Store: newFakeStore()})

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/hosts/"+uuid.New().String(), nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body=%s", rec.Code, rec.Body.String())
	}
}

func TestCreateScanNoRunner(t *testing.T) {
	cfg := Config{Store: newFakeStore()}
	r := Router(cfg)

	body := bytes.NewBufferString(`{"targets":["10.0.0.0/24"]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/scans", body)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotImplemented, rec.Body.String())
	}
	assertErrorBody(t, rec.Body.Bytes(), "scanner not wired")
}

func TestCreateScanNoTargets(t *testing.T) {
	cfg := Config{Store: newFakeStore(), Runner: newFakeRunner(nil)}
	r := Router(cfg)

	body := bytes.NewBufferString(`{"targets":[]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/scans", body)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
}

func TestCreateScanSuccessRunsInBackground(t *testing.T) {
	fs := newFakeStore()
	runner := newFakeRunner(nil)
	r := Router(Config{Store: fs, Runner: runner})

	reqBody := `{"targets":["10.0.0.0/24"],"credentials":[{"username":"admin","password":"hunter2"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/scans", bytes.NewBufferString(reqBody))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusCreated, rec.Body.String())
	}

	var got store.Scan
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if got.Status != "running" {
		t.Fatalf("status = %q, want running", got.Status)
	}
	if len(got.Targets) != 1 || got.Targets[0] != "10.0.0.0/24" {
		t.Fatalf("unexpected targets: %v", got.Targets)
	}

	// Response body must never echo credentials back.
	if bytes.Contains(rec.Body.Bytes(), []byte("hunter2")) {
		t.Fatalf("response body leaked credential: %s", rec.Body.String())
	}

	select {
	case <-runner.done:
	case <-time.After(2 * time.Second):
		t.Fatal("runner.Run was not invoked")
	}
	if len(runner.gotCreds) != 1 || runner.gotCreds[0].Password != "hunter2" {
		t.Fatalf("runner did not receive expected credentials: %+v", runner.gotCreds)
	}
}

func TestCreateScanRunnerFailureMarksScanFailed(t *testing.T) {
	fs := newFakeStore()
	runErr := errors.New("boom")
	runner := newFakeRunner(runErr)
	r := Router(Config{Store: fs, Runner: runner})

	body := bytes.NewBufferString(`{"targets":["10.0.0.0/24"]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/scans", body)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusCreated, rec.Body.String())
	}
	var created store.Scan
	if err := json.NewDecoder(rec.Body).Decode(&created); err != nil {
		t.Fatalf("decoding response: %v", err)
	}

	select {
	case <-runner.done:
	case <-time.After(2 * time.Second):
		t.Fatal("runner.Run was not invoked")
	}

	// Give the goroutine's FinishScan call a moment to land.
	deadline := time.Now().Add(2 * time.Second)
	var scan store.Scan
	for time.Now().Before(deadline) {
		fs.mu.Lock()
		scan = fs.scans[created.ID]
		fs.mu.Unlock()
		if scan.Status == "failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if scan.Status != "failed" {
		t.Fatalf("scan status = %q, want failed", scan.Status)
	}
	if scan.Error == nil || *scan.Error != "boom" {
		t.Fatalf("scan error = %v, want \"boom\"", scan.Error)
	}
}

func TestListScansAndGetScan(t *testing.T) {
	fs := newFakeStore()
	id := uuid.New()
	fs.scans[id] = store.Scan{ID: id, Targets: []string{"10.0.0.0/24"}, Status: "running", StartedAt: time.Now()}
	r := Router(Config{Store: fs})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/scans", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/scans/"+id.String(), nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status = %d, body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/scans/"+uuid.New().String(), nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get missing status = %d, want 404", rec.Code)
	}
}

func assertErrorBody(t *testing.T, body []byte, wantSubstr string) {
	t.Helper()
	var got errorResponse
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decoding error body: %v (body=%s)", err, body)
	}
	if got.Error == "" {
		t.Fatalf("empty error message in body: %s", body)
	}
	if !bytes.Contains([]byte(got.Error), []byte(wantSubstr)) {
		t.Fatalf("error = %q, want substring %q", got.Error, wantSubstr)
	}
}
