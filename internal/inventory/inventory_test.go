package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

// fakeHostStore is an in-memory hostStore for unit-testing Service without
// Postgres.
type fakeHostStore struct {
	upserted []store.UpsertHostParams
	finished []store.FinishScanParams
	err      error

	// hosts, keyed by lower(system_id), backs FindHostBySystemID.
	hosts map[string]store.Host
	// snapshots inserted via InsertSnapshot, in call order.
	snapshots []store.InsertSnapshotParams
	// factsUpdates records every UpdateHostFacts call, in call order.
	factsUpdates []store.UpdateHostFactsParams
	// labelUpdates records every UpdateHostLabels call, in call order.
	labelUpdates []map[string]string

	findHostErr       error
	insertSnapshotErr error
	updateFactsErr    error
	updateLabelsErr   error
}

func (f *fakeHostStore) UpsertHost(ctx context.Context, p store.UpsertHostParams) (store.Host, error) {
	if f.err != nil {
		return store.Host{}, f.err
	}
	f.upserted = append(f.upserted, p)
	return store.Host{Endpoint: p.Endpoint, SystemID: p.SystemID}, nil
}

func (f *fakeHostStore) FinishScan(ctx context.Context, p store.FinishScanParams) (store.Scan, error) {
	f.finished = append(f.finished, p)
	return store.Scan{ID: p.ID, Status: p.Status}, nil
}

func (f *fakeHostStore) FindHostBySystemID(ctx context.Context, systemID string) (store.Host, error) {
	if f.findHostErr != nil {
		return store.Host{}, f.findHostErr
	}
	h, ok := f.hosts[strings.ToLower(systemID)]
	if !ok {
		return store.Host{}, store.ErrNotFound
	}
	return h, nil
}

func (f *fakeHostStore) InsertSnapshot(ctx context.Context, p store.InsertSnapshotParams) (store.Snapshot, error) {
	if f.insertSnapshotErr != nil {
		return store.Snapshot{}, f.insertSnapshotErr
	}
	f.snapshots = append(f.snapshots, p)
	return store.Snapshot{
		ID:            uuid.New(),
		HostID:        p.HostID,
		TakenAt:       time.Now(),
		SchemaVersion: p.SchemaVersion,
		Manifest:      p.Manifest,
	}, nil
}

func (f *fakeHostStore) UpdateHostFacts(ctx context.Context, p store.UpdateHostFactsParams) (store.Host, error) {
	if f.updateFactsErr != nil {
		return store.Host{}, f.updateFactsErr
	}
	f.factsUpdates = append(f.factsUpdates, p)
	h := f.hosts[hostKeyByID(f.hosts, p.ID)]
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
	f.hosts[strings.ToLower(h.SystemID)] = h
	return h, nil
}

func (f *fakeHostStore) UpdateHostLabels(ctx context.Context, id uuid.UUID, labels map[string]string) (store.Host, error) {
	if f.updateLabelsErr != nil {
		return store.Host{}, f.updateLabelsErr
	}
	f.labelUpdates = append(f.labelUpdates, labels)
	h := f.hosts[hostKeyByID(f.hosts, id)]
	h.Labels = labels
	f.hosts[strings.ToLower(h.SystemID)] = h
	return h, nil
}

// hostKeyByID finds the map key for a host by its ID — the fake store keys
// hosts by lower(system_id), not ID, so UpdateHostFacts (which is only given
// an ID) needs a reverse lookup.
func hostKeyByID(hosts map[string]store.Host, id uuid.UUID) string {
	for k, h := range hosts {
		if h.ID == id {
			return k
		}
	}
	return ""
}

func TestRecordScanResults(t *testing.T) {
	fs := &fakeHostStore{}
	svc := New(fs)
	scanID := uuid.New()

	results := ScanResults{
		{
			Endpoint:       "https://10.0.0.5",
			RedfishVersion: "1.9.0",
			Systems: []SystemResult{
				{SystemID: "System.Embedded.1", Vendor: "Dell", Model: "R650", Raw: json.RawMessage(`{"a":1}`)},
			},
		},
		{
			Endpoint:       "https://10.0.0.6",
			RedfishVersion: "1.9.0",
			Systems: []SystemResult{
				{SystemID: "1"},
				{SystemID: "2"},
			},
		},
	}

	if err := svc.RecordScanResults(context.Background(), scanID, results); err != nil {
		t.Fatalf("RecordScanResults: %v", err)
	}

	if len(fs.upserted) != 3 {
		t.Fatalf("upserted %d hosts, want 3", len(fs.upserted))
	}
	if fs.upserted[0].Endpoint != "https://10.0.0.5" || fs.upserted[0].SystemID != "System.Embedded.1" {
		t.Fatalf("unexpected first upsert: %+v", fs.upserted[0])
	}
	if fs.upserted[0].Vendor == nil || *fs.upserted[0].Vendor != "Dell" {
		t.Fatalf("vendor not carried through: %+v", fs.upserted[0])
	}

	if len(fs.finished) != 1 {
		t.Fatalf("FinishScan called %d times, want 1", len(fs.finished))
	}
	got := fs.finished[0]
	if got.ID != scanID || got.Status != "completed" || got.FoundEndpoints != 2 || got.FoundSystems != 3 {
		t.Fatalf("unexpected FinishScan params: %+v", got)
	}
}

func TestRecordScanResultsUpsertError(t *testing.T) {
	fs := &fakeHostStore{err: errors.New("db down")}
	svc := New(fs)

	results := ScanResults{{Endpoint: "https://10.0.0.5", Systems: []SystemResult{{SystemID: "1"}}}}
	err := svc.RecordScanResults(context.Background(), uuid.New(), results)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestRecordScanFailure(t *testing.T) {
	fs := &fakeHostStore{}
	svc := New(fs)
	scanID := uuid.New()

	if err := svc.RecordScanFailure(context.Background(), scanID, errors.New("unreachable")); err != nil {
		t.Fatalf("RecordScanFailure: %v", err)
	}
	if len(fs.finished) != 1 {
		t.Fatalf("FinishScan called %d times, want 1", len(fs.finished))
	}
	got := fs.finished[0]
	if got.Status != "failed" || got.Error == nil || *got.Error != "unreachable" {
		t.Fatalf("unexpected FinishScan params: %+v", got)
	}
}

func TestStrPtr(t *testing.T) {
	if strPtr("") != nil {
		t.Fatal("strPtr(\"\") should be nil")
	}
	if got := strPtr("x"); got == nil || *got != "x" {
		t.Fatalf("strPtr(\"x\") = %v", got)
	}
}

// --- RecordInspection ---

func testManifest(systemUUID string) Manifest {
	return Manifest{
		SchemaVersion: SupportedSchemaVersion,
		SystemUUID:    systemUUID,
		CollectedAt:   time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC),
		Facts: Facts{
			System: SystemFacts{Manufacturer: "QEMU", Product: "Standard PC", Serial: "abc123"},
			CPU:    CPUFacts{Arch: "x86_64", Model: "QEMU Virtual CPU", Sockets: 1, Cores: 4, Threads: 8},
			Memory: MemoryFacts{TotalBytes: 17179869184},
			Disks: []DiskFacts{
				{Name: "vda", Model: "QEMU HARDDISK", SizeBytes: 21474836480, Rotational: false},
			},
			NICs: []NICFacts{
				{Name: "eth0", MAC: "52:54:00:12:34:56", LLDP: &LLDPFacts{Chassis: "sw1", Port: "1/1"}},
				{Name: "eth1", MAC: "52:54:00:12:34:57"},
			},
		},
	}
}

func TestRecordInspectionUnknownSystem(t *testing.T) {
	fs := &fakeHostStore{hosts: map[string]store.Host{}}
	svc := New(fs)

	_, err := svc.RecordInspection(context.Background(), testManifest("deadbeef-0000-0000-0000-000000000000"))
	if !errors.Is(err, ErrUnknownSystem) {
		t.Fatalf("err = %v, want ErrUnknownSystem", err)
	}
	if len(fs.snapshots) != 0 {
		t.Fatalf("snapshot stored for unknown system: %+v", fs.snapshots)
	}
	if len(fs.factsUpdates) != 0 {
		t.Fatalf("facts updated for unknown system: %+v", fs.factsUpdates)
	}
}

func TestRecordInspectionMatchesCaseInsensitively(t *testing.T) {
	hostID := uuid.New()
	systemID := "AAAA-BBBB-CCCC"
	fs := &fakeHostStore{hosts: map[string]store.Host{
		strings.ToLower(systemID): {ID: hostID, SystemID: systemID, State: "discovered"},
	}}
	svc := New(fs)

	m := testManifest(strings.ToLower(systemID)) // manifest always lowercase per contract
	snap, err := svc.RecordInspection(context.Background(), m)
	if err != nil {
		t.Fatalf("RecordInspection: %v", err)
	}
	if snap.HostID != hostID {
		t.Fatalf("snapshot host_id = %s, want %s", snap.HostID, hostID)
	}
	if snap.SchemaVersion != SupportedSchemaVersion {
		t.Fatalf("snapshot schema_version = %d, want %d", snap.SchemaVersion, SupportedSchemaVersion)
	}

	if len(fs.snapshots) != 1 {
		t.Fatalf("snapshots stored = %d, want 1", len(fs.snapshots))
	}
	if fs.snapshots[0].HostID != hostID {
		t.Fatalf("stored snapshot host_id = %s, want %s", fs.snapshots[0].HostID, hostID)
	}
	// The manifest we stored must round-trip the exact facts (spot-check nested fields).
	var stored Manifest
	if err := json.Unmarshal(fs.snapshots[0].Manifest, &stored); err != nil {
		t.Fatalf("unmarshaling stored manifest: %v", err)
	}
	if stored.Facts.CPU.Model != "QEMU Virtual CPU" || len(stored.Facts.NICs) != 2 {
		t.Fatalf("stored manifest facts mismatch: %+v", stored.Facts)
	}

	if len(fs.factsUpdates) != 1 {
		t.Fatalf("facts updates = %d, want 1", len(fs.factsUpdates))
	}
	fu := fs.factsUpdates[0]
	if fu.ID != hostID {
		t.Fatalf("UpdateHostFacts id = %s, want %s", fu.ID, hostID)
	}
	if fu.CPUArch == nil || *fu.CPUArch != "x86_64" {
		t.Fatalf("CPUArch = %v, want x86_64", fu.CPUArch)
	}
	if fu.CPUCores == nil || *fu.CPUCores != 4 {
		t.Fatalf("CPUCores = %v, want 4", fu.CPUCores)
	}
	if fu.MemoryBytes == nil || *fu.MemoryBytes != 17179869184 {
		t.Fatalf("MemoryBytes = %v, want 17179869184", fu.MemoryBytes)
	}
	if fu.DiskCount == nil || *fu.DiskCount != 1 {
		t.Fatalf("DiskCount = %v, want 1", fu.DiskCount)
	}
	if fu.NICCount == nil || *fu.NICCount != 2 {
		t.Fatalf("NICCount = %v, want 2", fu.NICCount)
	}
	if fu.GPUCount == nil || *fu.GPUCount != 0 {
		t.Fatalf("GPUCount = %v, want 0", fu.GPUCount)
	}

	got := fs.hosts[strings.ToLower(systemID)]
	if got.State != "inspected" {
		t.Fatalf("host state = %q, want inspected", got.State)
	}
	if got.InspectedAt == nil {
		t.Fatal("InspectedAt not set after RecordInspection")
	}
}

func TestRecordInspectionReInspectionFromAnyState(t *testing.T) {
	hostID := uuid.New()
	systemID := "reinspect-me"
	fs := &fakeHostStore{hosts: map[string]store.Host{
		strings.ToLower(systemID): {ID: hostID, SystemID: systemID, State: "provisioned"},
	}}
	svc := New(fs)

	if _, err := svc.RecordInspection(context.Background(), testManifest(systemID)); err != nil {
		t.Fatalf("RecordInspection (1st): %v", err)
	}
	// A second inspection must succeed too — re-inspection is allowed from
	// any state, not just "discovered".
	if _, err := svc.RecordInspection(context.Background(), testManifest(systemID)); err != nil {
		t.Fatalf("RecordInspection (2nd, re-inspection): %v", err)
	}

	if len(fs.snapshots) != 2 {
		t.Fatalf("snapshots stored = %d, want 2 (one per inspection, versioned)", len(fs.snapshots))
	}
	got := fs.hosts[strings.ToLower(systemID)]
	if got.State != "inspected" {
		t.Fatalf("host state after re-inspection = %q, want inspected", got.State)
	}
}

func TestRecordInspectionStoreErrorPropagates(t *testing.T) {
	hostID := uuid.New()
	systemID := "err-host"
	fs := &fakeHostStore{
		hosts:             map[string]store.Host{strings.ToLower(systemID): {ID: hostID, SystemID: systemID}},
		insertSnapshotErr: errors.New("db down"),
	}
	svc := New(fs)

	if _, err := svc.RecordInspection(context.Background(), testManifest(systemID)); err == nil {
		t.Fatal("expected error from InsertSnapshot failure, got nil")
	}
}

func TestDeriveAutoLabelsAndMerge(t *testing.T) {
	facts := Facts{
		System: SystemFacts{Manufacturer: "QEMU", Product: "Standard PC (Q35)", Serial: "s"},
		CPU:    CPUFacts{Arch: "amd64"},
	}
	auto := DeriveAutoLabels(facts)
	want := map[string]string{"vendor": "qemu", "arch": "amd64", "model": "Standard PC (Q35)"}
	for k, v := range want {
		if auto[k] != v {
			t.Errorf("auto[%q] = %q, want %q", k, auto[k], v)
		}
	}

	// User labels survive; reserved keys are overwritten even if user-set;
	// a reserved key that no longer derives is removed.
	existing := map[string]string{
		"team":   "ml",     // user label: preserved
		"vendor": "forged", // reserved key: system wins
		"model":  "stale",  // reserved key: recomputed
	}
	merged := MergeLabels(existing, auto)
	if merged["team"] != "ml" {
		t.Errorf("user label lost: %v", merged)
	}
	if merged["vendor"] != "qemu" || merged["model"] != "Standard PC (Q35)" {
		t.Errorf("reserved keys not system-owned: %v", merged)
	}
	// Empty facts: reserved keys disappear, user keys stay.
	merged2 := MergeLabels(merged, DeriveAutoLabels(Facts{}))
	if _, ok := merged2["vendor"]; ok {
		t.Errorf("stale reserved key lingered: %v", merged2)
	}
	if merged2["team"] != "ml" {
		t.Errorf("user label lost on re-derive: %v", merged2)
	}
	// Inputs not mutated.
	if existing["vendor"] != "forged" {
		t.Errorf("MergeLabels mutated its input: %v", existing)
	}
}

func TestRecordInspectionDerivesLabels(t *testing.T) {
	hostID := uuid.New()
	fs := &fakeHostStore{hosts: map[string]store.Host{
		"sys-1": {ID: hostID, SystemID: "SYS-1", Labels: map[string]string{"team": "ml", "vendor": "old"}},
	}}
	svc := New(fs)

	m := Manifest{
		SchemaVersion: 1,
		SystemUUID:    "sys-1",
		CollectedAt:   time.Now(),
		Facts: Facts{
			System: SystemFacts{Manufacturer: "QEMU", Product: "q35", Serial: "s1"},
			CPU:    CPUFacts{Arch: "amd64", Cores: 2},
			Memory: MemoryFacts{TotalBytes: 1 << 30},
		},
	}
	if _, err := svc.RecordInspection(context.Background(), m); err != nil {
		t.Fatalf("RecordInspection: %v", err)
	}
	if len(fs.labelUpdates) != 1 {
		t.Fatalf("labelUpdates = %d, want 1", len(fs.labelUpdates))
	}
	got := fs.labelUpdates[0]
	if got["vendor"] != "qemu" || got["arch"] != "amd64" || got["model"] != "q35" {
		t.Errorf("auto labels = %v", got)
	}
	if got["team"] != "ml" {
		t.Errorf("user label lost: %v", got)
	}
}
