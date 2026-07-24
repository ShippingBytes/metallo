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

func testScan(status string) Scan {
	return Scan{
		ID:             uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"),
		Targets:        []string{"10.0.0.0/24"},
		Status:         status,
		FoundEndpoints: 4,
		FoundSystems:   4,
		StartedAt:      time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func TestRunScansListTable(t *testing.T) {
	scan := testScan("succeeded")
	finished := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	scan.FinishedAt = &finished

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]Scan{scan})
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runScansList([]string{"--server", ts.URL}, &stdout, &stderr); err != nil {
		t.Fatalf("runScansList: %v (stderr: %s)", err, stderr.String())
	}

	out := stdout.String()
	for _, want := range []string{"aaaaaaaa", "succeeded", "10.0.0.0/24", "4", "1 scan(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("table output missing %q; got:\n%s", want, out)
		}
	}
}

func TestRunScansGetJSON(t *testing.T) {
	scan := testScan("running")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(scan)
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	if err := runScansGet([]string{"--server", ts.URL, "--json", scan.ID.String()}, &stdout, &stderr); err != nil {
		t.Fatalf("runScansGet: %v (stderr: %s)", err, stderr.String())
	}

	var got Scan
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decoding JSON output: %v\noutput: %s", err, stdout.String())
	}
	if got.ID != scan.ID || got.Status != "running" {
		t.Fatalf("got %+v, want id=%s status=running", got, scan.ID)
	}
}

func TestRunScansStartPrintsScanID(t *testing.T) {
	var gotReq createScanRequest
	scan := testScan("running")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method %s", r.Method)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(scan)
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	err := runScansStart([]string{
		"--server", ts.URL,
		"--targets", "10.0.0.0/24",
		"--cred", "admin:hunter2",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("runScansStart: %v (stderr: %s)", err, stderr.String())
	}

	if !strings.Contains(stdout.String(), scan.ID.String()) {
		t.Errorf("expected scan id %s in output, got:\n%s", scan.ID, stdout.String())
	}
	if len(gotReq.Targets) != 1 || gotReq.Targets[0] != "10.0.0.0/24" {
		t.Errorf("server received targets %v, want [10.0.0.0/24]", gotReq.Targets)
	}
	if len(gotReq.Credentials) != 1 || gotReq.Credentials[0].Username != "admin" || gotReq.Credentials[0].Password != "hunter2" {
		t.Errorf("server received credentials %+v, want admin:hunter2", gotReq.Credentials)
	}
	// Credentials must never appear in CLI output.
	if strings.Contains(stdout.String(), "hunter2") || strings.Contains(stderr.String(), "hunter2") {
		t.Error("credential leaked into CLI output")
	}
}

func TestRunScansStartRequiresTargets(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runScansStart([]string{"--server", "http://unused"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected usage error, got nil")
	}
	if exitCodeFor(err) != exitUsageErr {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitUsageErr)
	}
}

func TestRunScansStartRejectsInvalidCred(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runScansStart([]string{
		"--server", "http://unused",
		"--targets", "10.0.0.0/24",
		"--cred", "no-colon-here",
	}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected usage error, got nil")
	}
	if exitCodeFor(err) != exitUsageErr {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitUsageErr)
	}
}

// TestRunScansStartWaitPolls simulates a scan transitioning from "running"
// to "succeeded" after a couple of polls, and asserts --wait blocks until
// the terminal status and reports it.
func TestRunScansStartWaitPolls(t *testing.T) {
	scan := testScan("running")
	var pollCount int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/scans", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(scan)
	})
	mux.HandleFunc("/api/v1/scans/"+scan.ID.String(), func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&pollCount, 1)
		resp := scan
		if n < 3 {
			resp.Status = "running"
		} else {
			resp.Status = "succeeded"
			finished := time.Now()
			resp.FinishedAt = &finished
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	err := runScansStart([]string{
		"--server", ts.URL,
		"--targets", "10.0.0.0/24",
		"--wait",
		"--poll-interval", "5ms",
		"--timeout", "5s",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("runScansStart: %v (stderr: %s)", err, stderr.String())
	}

	if got := atomic.LoadInt32(&pollCount); got < 3 {
		t.Errorf("expected at least 3 polls before terminal status, got %d", got)
	}
	if !strings.Contains(stdout.String(), "succeeded") {
		t.Errorf("expected terminal status in output, got:\n%s", stdout.String())
	}
}

// TestRunScansStartWaitFailedScanIsAnError asserts a scan that reaches
// status "failed" under --wait is reported as a command failure (non-zero
// exit), not silently swallowed.
func TestRunScansStartWaitFailedScanIsAnError(t *testing.T) {
	scan := testScan("running")
	scanErr := "no BMCs reachable"

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/scans", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(scan)
	})
	mux.HandleFunc("/api/v1/scans/"+scan.ID.String(), func(w http.ResponseWriter, r *http.Request) {
		resp := scan
		resp.Status = "failed"
		resp.Error = &scanErr
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	err := runScansStart([]string{
		"--server", ts.URL,
		"--targets", "10.0.0.0/24",
		"--wait",
		"--poll-interval", "5ms",
		"--timeout", "5s",
	}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected an error for a scan that finished failed, got nil")
	}
	if exitCodeFor(err) != exitAPIError {
		t.Errorf("exitCodeFor(%v) = %d, want %d", err, exitCodeFor(err), exitAPIError)
	}
	if !strings.Contains(stdout.String(), "failed") || !strings.Contains(stdout.String(), scanErr) {
		t.Errorf("expected failure detail in stdout, got:\n%s", stdout.String())
	}
}
