package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func ptr[T any](v T) *T { return &v }

func testHost() Host {
	return Host{
		ID:          uuid.MustParse("11111111-2222-3333-4444-555555555555"),
		Endpoint:    "10.0.0.5:443",
		SystemID:    "System.Embedded.1",
		Vendor:      ptr("Dell"),
		Model:       ptr("PowerEdge R640"),
		Serial:      ptr("ABC123"),
		PowerState:  ptr("On"),
		State:       "discovered",
		FirstSeen:   time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		LastSeen:    time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		CPUArch:     ptr("x86_64"),
		MemoryBytes: ptr(int64(64) * (1 << 30)),
	}
}

// newHostsFakeServer serves GET /api/v1/hosts, GET /api/v1/hosts/{id}, and
// GET /api/v1/hosts/{id}/snapshots against a single fixed host.
func newHostsFakeServer(t *testing.T, host Host, snaps []Snapshot) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/hosts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]Host{host})
	})
	idPath := "/api/v1/hosts/" + host.ID.String()
	mux.HandleFunc(idPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(host)
	})
	mux.HandleFunc(idPath+"/snapshots", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snaps)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func TestRunHostsListTable(t *testing.T) {
	ts := newHostsFakeServer(t, testHost(), nil)

	var stdout, stderr bytes.Buffer
	if err := runHostsList([]string{"--server", ts.URL}, &stdout, &stderr); err != nil {
		t.Fatalf("runHostsList: %v (stderr: %s)", err, stderr.String())
	}

	out := stdout.String()
	for _, want := range []string{"11111111", "10.0.0.5:443", "Dell", "PowerEdge R640", "ABC123", "On", "discovered", "x86_64", "64.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("table output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunHostsListJSON(t *testing.T) {
	host := testHost()
	ts := newHostsFakeServer(t, host, nil)

	var stdout, stderr bytes.Buffer
	if err := runHostsList([]string{"--server", ts.URL, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("runHostsList: %v (stderr: %s)", err, stderr.String())
	}

	var got []Host
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decoding JSON output: %v\noutput: %s", err, stdout.String())
	}
	if len(got) != 1 || got[0].ID != host.ID {
		t.Fatalf("got %+v, want one host with id %s", got, host.ID)
	}
}

func TestRunHostsGetDetail(t *testing.T) {
	host := testHost()
	ts := newHostsFakeServer(t, host, nil)

	var stdout, stderr bytes.Buffer
	if err := runHostsGet([]string{"--server", ts.URL, host.ID.String()}, &stdout, &stderr); err != nil {
		t.Fatalf("runHostsGet: %v (stderr: %s)", err, stderr.String())
	}

	out := stdout.String()
	for _, want := range []string{host.ID.String(), "10.0.0.5:443", "Dell", "64.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("detail output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunHostsGetWithSnapshots(t *testing.T) {
	host := testHost()
	snaps := []Snapshot{
		{ID: uuid.New(), HostID: host.ID, TakenAt: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), SchemaVersion: 1},
	}
	ts := newHostsFakeServer(t, host, snaps)

	var stdout, stderr bytes.Buffer
	if err := runHostsGet([]string{"--server", ts.URL, "--snapshots", host.ID.String()}, &stdout, &stderr); err != nil {
		t.Fatalf("runHostsGet: %v (stderr: %s)", err, stderr.String())
	}

	out := stdout.String()
	if !strings.Contains(out, "2026-01-03") {
		t.Errorf("expected snapshot table in output, got:\n%s", out)
	}
}

func TestRunHostsGetNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(errorResponse{Error: "host not found"})
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	err := runHostsGet([]string{"--server", ts.URL, uuid.New().String()}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for 404, got nil")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("expected *APIError, got %T", err)
	}
	if exitCodeFor(err) != exitAPIError {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitAPIError)
	}
	if apiErr.StatusCode != http.StatusNotFound {
		t.Errorf("StatusCode = %d, want 404", apiErr.StatusCode)
	}
}

func TestRunHostsGetRequiresExactlyOneArg(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runHostsGet([]string{"--server", "http://unused"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected usage error, got nil")
	}
	if exitCodeFor(err) != exitUsageErr {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitUsageErr)
	}
}
