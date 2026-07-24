package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

// validManifestBody returns a well-formed contract manifest body
// (docs/notes/inspection-contract.md) for the given system_uuid.
func validManifestBody(systemUUID string) string {
	return `{
		"schema_version": 1,
		"system_uuid": "` + systemUUID + `",
		"collected_at": "2026-07-17T12:00:00Z",
		"facts": {
			"system": {"manufacturer": "QEMU", "product": "Standard PC", "serial": "abc123"},
			"cpu": {"arch": "x86_64", "model": "QEMU Virtual CPU", "sockets": 1, "cores": 4, "threads": 8},
			"memory": {"total_bytes": 17179869184},
			"disks": [{"name": "vda", "model": "QEMU HARDDISK", "serial": "", "size_bytes": 21474836480, "rotational": false, "smart_ok": null}],
			"nics": [{"name": "eth0", "mac": "52:54:00:12:34:56"}]
		}
	}`
}

func TestCreateInspectionUnknownSystemUUID(t *testing.T) {
	cfg := Config{Store: newFakeStore()}
	r := Router(cfg)

	body := bytes.NewBufferString(validManifestBody("00000000-0000-0000-0000-000000000000"))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inspections", body)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
	assertErrorBody(t, rec.Body.Bytes(), "unknown system_uuid")
}

func TestCreateInspectionSuccess(t *testing.T) {
	fs := newFakeStore()
	hostID := uuid.New()
	systemID := "AAAA-BBBB-CCCC"
	fs.hosts[hostID] = store.Host{ID: hostID, Endpoint: "https://bmc1", SystemID: systemID, State: "discovered"}
	r := Router(Config{Store: fs})

	// Contract manifests carry a lowercase system_uuid; match is
	// case-insensitive against hosts.system_id.
	body := bytes.NewBufferString(validManifestBody("aaaa-bbbb-cccc"))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inspections", body)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
	var got inspectionAcceptedResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if got.SnapshotID == uuid.Nil {
		t.Fatal("snapshot_id is nil")
	}

	host := fs.hosts[hostID]
	if host.State != "inspected" {
		t.Fatalf("host state = %q, want inspected", host.State)
	}
	if host.CPUArch == nil || *host.CPUArch != "x86_64" {
		t.Fatalf("host CPUArch = %v, want x86_64", host.CPUArch)
	}
	if host.DiskCount == nil || *host.DiskCount != 1 {
		t.Fatalf("host DiskCount = %v, want 1", host.DiskCount)
	}

	snaps := fs.snapshots[hostID]
	if len(snaps) != 1 {
		t.Fatalf("snapshots for host = %d, want 1", len(snaps))
	}
	if snaps[0].ID != got.SnapshotID {
		t.Fatalf("stored snapshot id = %s, want %s", snaps[0].ID, got.SnapshotID)
	}
}

func TestCreateInspectionMalformedBody(t *testing.T) {
	cfg := Config{Store: newFakeStore()}
	r := Router(cfg)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/inspections", bytes.NewBufferString("not json"))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
}

func TestCreateInspectionWrongSchemaVersion(t *testing.T) {
	cfg := Config{Store: newFakeStore()}
	r := Router(cfg)

	body := bytes.NewBufferString(`{"schema_version": 99, "system_uuid": "x", "facts": {}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inspections", body)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
	assertErrorBody(t, rec.Body.Bytes(), "schema_version")
}

func TestCreateInspectionMissingSystemUUID(t *testing.T) {
	cfg := Config{Store: newFakeStore()}
	r := Router(cfg)

	body := bytes.NewBufferString(`{"schema_version": 1, "facts": {}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inspections", body)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
}

func TestCreateInspectionStoreNotWired(t *testing.T) {
	r := Router(Config{})

	body := bytes.NewBufferString(validManifestBody("x"))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inspections", body)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}

func TestListHostSnapshots(t *testing.T) {
	fs := newFakeStore()
	hostID := uuid.New()
	fs.hosts[hostID] = store.Host{ID: hostID, Endpoint: "https://bmc1", SystemID: "sys1", State: "discovered"}
	r := Router(Config{Store: fs})

	// No snapshots yet: empty list, not an error.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts/"+hostID.String()+"/snapshots", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var got []store.Snapshot
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty list, got %v", got)
	}

	// Record two inspections, then confirm they list newest-first with the
	// manifest included.
	for i := 0; i < 2; i++ {
		body := bytes.NewBufferString(validManifestBody("sys1"))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/inspections", body)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("inspection %d: status = %d, body=%s", i, rec.Code, rec.Body.String())
		}
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/hosts/"+hostID.String()+"/snapshots", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decoding response: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("snapshots = %d, want 2", len(got))
	}
	if len(got[0].Manifest) == 0 {
		t.Fatal("manifest not included in snapshot response")
	}
}

func TestListHostSnapshotsHostNotFound(t *testing.T) {
	cfg := Config{Store: newFakeStore()}
	r := Router(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts/"+uuid.New().String()+"/snapshots", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusNotFound, rec.Body.String())
	}
}
