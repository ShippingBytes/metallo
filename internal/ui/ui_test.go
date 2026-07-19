package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gianarb/prospect/internal/api"
	"github.com/gianarb/prospect/internal/store"
)

// fakeStore is a minimal in-memory api.Store for exercising template
// rendering end to end (catching runtime template errors that `go build`
// cannot, since html/template only validates a template at Execute time).
type fakeStore struct {
	hosts     map[uuid.UUID]store.Host
	scans     map[uuid.UUID]store.Scan
	snapshots map[uuid.UUID][]store.Snapshot
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		hosts:     map[uuid.UUID]store.Host{},
		scans:     map[uuid.UUID]store.Scan{},
		snapshots: map[uuid.UUID][]store.Snapshot{},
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
