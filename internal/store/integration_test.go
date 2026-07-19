package store

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// TestIntegrationStoreLifecycle exercises New (which applies migrations),
// UpsertHost, ListHosts, GetHost, CreateScan, FinishScan, GetScan, and
// ListScans against a real Postgres instance. It SKIPs unless
// PROSPECT_TEST_DB_URL is set — see hack/dev/test-db.sh, which starts a
// local Postgres, sets that env var, and runs `go test -run Integration`.
func TestIntegrationStoreLifecycle(t *testing.T) {
	dsn := os.Getenv("PROSPECT_TEST_DB_URL")
	if dsn == "" {
		t.Skip("PROSPECT_TEST_DB_URL not set; skipping store integration test (see hack/dev/test-db.sh)")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st, err := New(ctx, dsn)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(st.Close)

	// Fresh-db migration idempotency: opening a second Store against the
	// same DSN must not fail re-applying migrations.
	st2, err := New(ctx, dsn)
	if err != nil {
		t.Fatalf("New (second open, migrations must be idempotent): %v", err)
	}
	st2.Close()

	raw := json.RawMessage(`{"Model":{"@odata.id":"/redfish/v1/Systems/1"}}`)
	vendor := "Dell"
	model := "PowerEdge R650"

	host, err := st.UpsertHost(ctx, UpsertHostParams{
		Endpoint:   "https://10.0.0.5",
		SystemID:   "System.Embedded.1",
		Vendor:     &vendor,
		Model:      &model,
		PowerState: strPtrTest("On"),
		Raw:        raw,
	})
	if err != nil {
		t.Fatalf("UpsertHost (insert): %v", err)
	}
	if host.State != "discovered" {
		t.Fatalf("state = %q, want discovered (table default)", host.State)
	}
	firstSeen := host.FirstSeen

	// Re-upsert with the same natural key: must update in place, not insert
	// a second row, and must not touch state.
	newModel := "PowerEdge R660"
	host2, err := st.UpsertHost(ctx, UpsertHostParams{
		Endpoint: "https://10.0.0.5",
		SystemID: "System.Embedded.1",
		Model:    &newModel,
		Raw:      raw,
	})
	if err != nil {
		t.Fatalf("UpsertHost (update): %v", err)
	}
	if host2.ID != host.ID {
		t.Fatalf("upsert on conflict created a new row: %s != %s", host2.ID, host.ID)
	}
	if host2.Model == nil || *host2.Model != newModel {
		t.Fatalf("Model = %v, want %q", host2.Model, newModel)
	}
	if !host2.FirstSeen.Equal(firstSeen) {
		t.Fatalf("first_seen changed on update: %v != %v", host2.FirstSeen, firstSeen)
	}
	if !host2.LastSeen.After(host.LastSeen) && !host2.LastSeen.Equal(host.LastSeen) {
		t.Fatalf("last_seen did not advance: %v -> %v", host.LastSeen, host2.LastSeen)
	}

	got, err := st.GetHost(ctx, host.ID)
	if err != nil {
		t.Fatalf("GetHost: %v", err)
	}
	if got.Endpoint != "https://10.0.0.5" {
		t.Fatalf("GetHost endpoint = %q", got.Endpoint)
	}

	hosts, err := st.ListHosts(ctx)
	if err != nil {
		t.Fatalf("ListHosts: %v", err)
	}
	if len(hosts) == 0 {
		t.Fatal("ListHosts returned no rows")
	}

	if _, err := st.GetHost(ctx, host.ID); err != nil {
		t.Fatalf("GetHost sanity re-check: %v", err)
	}
	if _, err := st.GetHost(ctx, badUUID()); err != ErrNotFound {
		t.Fatalf("GetHost for missing id: err = %v, want ErrNotFound", err)
	}

	// --- scans ---

	scan, err := st.CreateScan(ctx, []string{"10.0.0.0/24"})
	if err != nil {
		t.Fatalf("CreateScan: %v", err)
	}
	if scan.Status != "running" {
		t.Fatalf("scan status = %q, want running", scan.Status)
	}
	if scan.FinishedAt != nil {
		t.Fatalf("scan FinishedAt should be nil for a running scan, got %v", scan.FinishedAt)
	}

	finished, err := st.FinishScan(ctx, FinishScanParams{
		ID:             scan.ID,
		Status:         "completed",
		FoundEndpoints: 1,
		FoundSystems:   1,
	})
	if err != nil {
		t.Fatalf("FinishScan: %v", err)
	}
	if finished.Status != "completed" || finished.FoundEndpoints != 1 || finished.FoundSystems != 1 {
		t.Fatalf("unexpected finished scan: %+v", finished)
	}
	if finished.FinishedAt == nil {
		t.Fatal("FinishedAt not set after FinishScan")
	}

	gotScan, err := st.GetScan(ctx, scan.ID)
	if err != nil {
		t.Fatalf("GetScan: %v", err)
	}
	if gotScan.Status != "completed" {
		t.Fatalf("GetScan status = %q, want completed", gotScan.Status)
	}

	scans, err := st.ListScans(ctx)
	if err != nil {
		t.Fatalf("ListScans: %v", err)
	}
	if len(scans) == 0 {
		t.Fatal("ListScans returned no rows")
	}

	// --- Phase 2 inspection: snapshots + summary facts + case-insensitive
	// system_id lookup (docs/notes/inspection-contract.md) ---

	inspectHost, err := st.UpsertHost(ctx, UpsertHostParams{
		Endpoint: "https://10.0.0.9",
		SystemID: "Mixed-Case-System-ID",
	})
	if err != nil {
		t.Fatalf("UpsertHost (inspection host): %v", err)
	}
	if inspectHost.State != "discovered" {
		t.Fatalf("inspection host state = %q, want discovered", inspectHost.State)
	}
	if inspectHost.InspectedAt != nil {
		t.Fatalf("InspectedAt should be nil before any inspection, got %v", inspectHost.InspectedAt)
	}
	beforeInspectLastSeen := inspectHost.LastSeen

	// FindHostBySystemID must match case-insensitively, both directions.
	found, err := st.FindHostBySystemID(ctx, "mixed-case-system-id")
	if err != nil {
		t.Fatalf("FindHostBySystemID (lowercase probe): %v", err)
	}
	if found.ID != inspectHost.ID {
		t.Fatalf("FindHostBySystemID matched wrong host: %s != %s", found.ID, inspectHost.ID)
	}
	found2, err := st.FindHostBySystemID(ctx, "MIXED-CASE-SYSTEM-ID")
	if err != nil {
		t.Fatalf("FindHostBySystemID (uppercase probe): %v", err)
	}
	if found2.ID != inspectHost.ID {
		t.Fatalf("FindHostBySystemID (uppercase) matched wrong host: %s != %s", found2.ID, inspectHost.ID)
	}
	if _, err := st.FindHostBySystemID(ctx, "no-such-system"); err != ErrNotFound {
		t.Fatalf("FindHostBySystemID for unknown system: err = %v, want ErrNotFound", err)
	}

	manifest := json.RawMessage(`{"schema_version":1,"system_uuid":"mixed-case-system-id","facts":{"cpu":{"arch":"x86_64"}}}`)
	snap, err := st.InsertSnapshot(ctx, InsertSnapshotParams{
		HostID:        inspectHost.ID,
		SchemaVersion: 1,
		Manifest:      manifest,
	})
	if err != nil {
		t.Fatalf("InsertSnapshot: %v", err)
	}
	if snap.HostID != inspectHost.ID || snap.SchemaVersion != 1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if string(snap.Manifest) == "" {
		t.Fatal("snapshot manifest round-tripped empty")
	}

	// A second, newer snapshot — GetLatestSnapshot and ListSnapshotsByHost
	// must both put it first.
	manifest2 := json.RawMessage(`{"schema_version":1,"system_uuid":"mixed-case-system-id","facts":{"cpu":{"arch":"arm64"}}}`)
	snap2, err := st.InsertSnapshot(ctx, InsertSnapshotParams{
		HostID:        inspectHost.ID,
		SchemaVersion: 1,
		Manifest:      manifest2,
	})
	if err != nil {
		t.Fatalf("InsertSnapshot (2nd): %v", err)
	}

	latest, err := st.GetLatestSnapshot(ctx, inspectHost.ID)
	if err != nil {
		t.Fatalf("GetLatestSnapshot: %v", err)
	}
	if latest.ID != snap2.ID {
		t.Fatalf("GetLatestSnapshot returned %s, want the newer snapshot %s", latest.ID, snap2.ID)
	}

	snapshots, err := st.ListSnapshotsByHost(ctx, inspectHost.ID)
	if err != nil {
		t.Fatalf("ListSnapshotsByHost: %v", err)
	}
	if len(snapshots) != 2 {
		t.Fatalf("ListSnapshotsByHost returned %d rows, want 2", len(snapshots))
	}
	if snapshots[0].ID != snap2.ID || snapshots[1].ID != snap.ID {
		t.Fatalf("ListSnapshotsByHost not newest-first: %+v", snapshots)
	}

	// UpdateHostFacts denormalizes summary facts, flips state to
	// "inspected" from any prior state, stamps inspected_at, and must not
	// touch last_seen.
	arch := "x86_64"
	cpuModel := "QEMU Virtual CPU"
	cores := 4
	memBytes := int64(17179869184)
	diskCount := 2
	nicCount := 1
	gpuCount := 0
	updated, err := st.UpdateHostFacts(ctx, UpdateHostFactsParams{
		ID:          inspectHost.ID,
		CPUArch:     &arch,
		CPUModel:    &cpuModel,
		CPUCores:    &cores,
		MemoryBytes: &memBytes,
		DiskCount:   &diskCount,
		NICCount:    &nicCount,
		GPUCount:    &gpuCount,
	})
	if err != nil {
		t.Fatalf("UpdateHostFacts: %v", err)
	}
	if updated.State != "inspected" {
		t.Fatalf("host state after UpdateHostFacts = %q, want inspected", updated.State)
	}
	if updated.CPUArch == nil || *updated.CPUArch != arch {
		t.Fatalf("CPUArch = %v, want %q", updated.CPUArch, arch)
	}
	if updated.CPUCores == nil || *updated.CPUCores != cores {
		t.Fatalf("CPUCores = %v, want %d", updated.CPUCores, cores)
	}
	if updated.MemoryBytes == nil || *updated.MemoryBytes != memBytes {
		t.Fatalf("MemoryBytes = %v, want %d", updated.MemoryBytes, memBytes)
	}
	if updated.DiskCount == nil || *updated.DiskCount != diskCount {
		t.Fatalf("DiskCount = %v, want %d", updated.DiskCount, diskCount)
	}
	if updated.InspectedAt == nil {
		t.Fatal("InspectedAt not set after UpdateHostFacts")
	}
	if !updated.LastSeen.Equal(beforeInspectLastSeen) {
		t.Fatalf("last_seen changed by UpdateHostFacts: %v -> %v", beforeInspectLastSeen, updated.LastSeen)
	}

	// Re-inspection is allowed from any state, including a state UpdateHostFacts
	// itself does not set (e.g. simulating a host that moved on to "provisioned"
	// before being re-inspected).
	if _, err := st.pool.Exec(ctx, `UPDATE hosts SET state = 'provisioned' WHERE id = $1`, toPgUUID(inspectHost.ID)); err != nil {
		t.Fatalf("test setup: forcing state to provisioned: %v", err)
	}
	reinspected, err := st.UpdateHostFacts(ctx, UpdateHostFactsParams{
		ID:          inspectHost.ID,
		CPUArch:     &arch,
		CPUModel:    &cpuModel,
		CPUCores:    &cores,
		MemoryBytes: &memBytes,
		DiskCount:   &diskCount,
		NICCount:    &nicCount,
		GPUCount:    &gpuCount,
	})
	if err != nil {
		t.Fatalf("UpdateHostFacts (re-inspection): %v", err)
	}
	if reinspected.State != "inspected" {
		t.Fatalf("host state after re-inspection = %q, want inspected (re-inspection must succeed from any state)", reinspected.State)
	}

	if _, err := st.UpdateHostFacts(ctx, UpdateHostFactsParams{ID: badUUID()}); err != ErrNotFound {
		t.Fatalf("UpdateHostFacts for missing host: err = %v, want ErrNotFound", err)
	}
	if _, err := st.GetLatestSnapshot(ctx, badUUID()); err != ErrNotFound {
		t.Fatalf("GetLatestSnapshot for host with no snapshots: err = %v, want ErrNotFound", err)
	}
}

func strPtrTest(s string) *string { return &s }

func badUUID() (u [16]byte) { return } // zero UUID; valid shape, unlikely to exist

// TestIntegrationInspectionTokenLifecycle exercises the single-use / expiry /
// constant-time-accept path of inspection tokens against a real Postgres. It
// SKIPs unless PROSPECT_TEST_DB_URL is set (see hack/dev/test-db.sh).
func TestIntegrationInspectionTokenLifecycle(t *testing.T) {
	dsn := os.Getenv("PROSPECT_TEST_DB_URL")
	if dsn == "" {
		t.Skip("PROSPECT_TEST_DB_URL not set; skipping inspection-token integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st, err := New(ctx, dsn)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(st.Close)

	// Mint a token; the plaintext is chosen by the caller and only its hash is
	// stored. A fresh, unexpired token consumes exactly once.
	plaintext := "unit-token-" + time.Now().Format("150405.000000000")
	tok, err := st.CreateInspectionToken(ctx, plaintext, "admin@prospect.lab", time.Hour)
	if err != nil {
		t.Fatalf("CreateInspectionToken: %v", err)
	}
	if tok.CreatedBy != "admin@prospect.lab" || tok.UsedAt != nil {
		t.Fatalf("new token = %+v, want created_by set and used_at nil", tok)
	}

	used, err := st.ConsumeInspectionToken(ctx, plaintext)
	if err != nil {
		t.Fatalf("ConsumeInspectionToken (first use): %v", err)
	}
	if used.ID != tok.ID {
		t.Fatalf("consumed token id = %v, want %v", used.ID, tok.ID)
	}

	// Single-use: a second consume of the same plaintext is rejected.
	if _, err := st.ConsumeInspectionToken(ctx, plaintext); err != ErrTokenInvalid {
		t.Fatalf("second consume: err = %v, want ErrTokenInvalid", err)
	}

	// Unknown token is rejected (and indistinguishable from spent/expired).
	if _, err := st.ConsumeInspectionToken(ctx, "no-such-token"); err != ErrTokenInvalid {
		t.Fatalf("unknown token: err = %v, want ErrTokenInvalid", err)
	}

	// Expired token: minted with a negative TTL, cannot be consumed.
	expiredPlain := "expired-token-" + time.Now().Format("150405.000000000")
	if _, err := st.CreateInspectionToken(ctx, expiredPlain, "admin@prospect.lab", -time.Minute); err != nil {
		t.Fatalf("CreateInspectionToken (expired): %v", err)
	}
	if _, err := st.ConsumeInspectionToken(ctx, expiredPlain); err != ErrTokenInvalid {
		t.Fatalf("expired token consume: err = %v, want ErrTokenInvalid", err)
	}
}

// TestIntegrationAuditLog exercises the append-only audit writes and the
// newest-first, limited read. SKIPs unless PROSPECT_TEST_DB_URL is set.
func TestIntegrationAuditLog(t *testing.T) {
	dsn := os.Getenv("PROSPECT_TEST_DB_URL")
	if dsn == "" {
		t.Skip("PROSPECT_TEST_DB_URL not set; skipping audit integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st, err := New(ctx, dsn)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(st.Close)

	for i, path := range []string{"/api/v1/scans", "/api/v1/inspection-tokens"} {
		if _, err := st.InsertAuditEntry(ctx, InsertAuditEntryParams{
			Principal: "admin@prospect.lab",
			Role:      "admin",
			Method:    "POST",
			Path:      path,
			Status:    201,
			Detail:    []byte(`{"n":` + string(rune('0'+i)) + `}`),
		}); err != nil {
			t.Fatalf("InsertAuditEntry: %v", err)
		}
	}

	entries, err := st.ListAuditEntries(ctx, 1)
	if err != nil {
		t.Fatalf("ListAuditEntries: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("limit=1 returned %d entries, want 1", len(entries))
	}
	// Newest first: the last inserted path is the inspection-tokens one.
	if entries[0].Path != "/api/v1/inspection-tokens" {
		t.Fatalf("newest entry path = %q, want /api/v1/inspection-tokens", entries[0].Path)
	}
}
