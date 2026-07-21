package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

func TestRunHostsInspectRequiresExactlyOneArg(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := runHostsInspect([]string{"--server", "http://unused"}, &stdout, &stderr); err == nil {
		t.Fatal("expected usage error, got nil")
	} else if exitCodeFor(err) != exitUsageErr {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitUsageErr)
	}
}

// TestRunHostsInspectWaitPolls simulates the engine appending steps and
// transitioning queued -> running -> succeeded, and asserts --wait blocks
// until the terminal status, prints the step log, and exits cleanly.
func TestRunHostsInspectWaitPolls(t *testing.T) {
	hostID := uuid.New()
	actionID := uuid.New()
	var pollCount int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/hosts/"+hostID.String()+"/actions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(Action{ID: actionID, HostID: hostID, Type: "inspect", Status: "queued"})
	})
	mux.HandleFunc("/api/v1/actions/"+actionID.String(), func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&pollCount, 1)
		a := Action{ID: actionID, HostID: hostID, Type: "inspect"}
		switch {
		case n == 1:
			a.Status = "queued"
		case n < 3:
			a.Status = "running"
			a.Steps = []ActionStep{{At: time.Now(), Step: "bmc-boot", Detail: "virtual media inserted"}}
		default:
			a.Status = "succeeded"
			a.Steps = []ActionStep{
				{At: time.Now(), Step: "bmc-boot", Detail: "virtual media inserted"},
				{At: time.Now(), Step: "await-manifest", Detail: "manifest recorded"},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runHostsInspect([]string{
		"--server", ts.URL,
		hostID.String(),
		"--wait",
		"--poll-interval", "5ms",
		"--timeout", "5s",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("runHostsInspect: %v (stderr: %s)", err, stderr.String())
	}

	out := stdout.String()
	if !strings.Contains(out, "succeeded") {
		t.Errorf("expected terminal status in output, got:\n%s", out)
	}
	if !strings.Contains(out, "await-manifest") {
		t.Errorf("expected step log in output, got:\n%s", out)
	}
}

// TestRunHostsInspectWaitFailedIsError asserts a failed action under --wait is
// reported as a command failure (non-zero exit), not silently swallowed.
func TestRunHostsInspectWaitFailedIsError(t *testing.T) {
	hostID := uuid.New()
	actionID := uuid.New()
	errMsg := "build-iso: no external URL configured"

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/hosts/"+hostID.String()+"/actions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(Action{ID: actionID, HostID: hostID, Type: "inspect", Status: "queued"})
	})
	mux.HandleFunc("/api/v1/actions/"+actionID.String(), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Action{ID: actionID, HostID: hostID, Type: "inspect", Status: "failed", Error: &errMsg})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	err := runHostsInspect([]string{
		"--server", ts.URL,
		hostID.String(),
		"--wait",
		"--poll-interval", "5ms",
		"--timeout", "5s",
	}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for failed action, got nil")
	}
	if !strings.Contains(stdout.String(), "failed") {
		t.Errorf("expected failed status in output, got:\n%s", stdout.String())
	}
}
