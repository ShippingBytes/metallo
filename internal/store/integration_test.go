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
}

func strPtrTest(s string) *string { return &s }

func badUUID() (u [16]byte) { return } // zero UUID; valid shape, unlikely to exist
