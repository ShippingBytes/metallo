package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunNoArgsIsUsageError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(nil, &stdout, &stderr)
	if code != exitUsageErr {
		t.Errorf("exit code = %d, want %d", code, exitUsageErr)
	}
}

func TestRunUnknownCommandIsUsageError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"frobnicate"}, &stdout, &stderr)
	if code != exitUsageErr {
		t.Errorf("exit code = %d, want %d", code, exitUsageErr)
	}
	if !strings.Contains(stderr.String(), "frobnicate") {
		t.Errorf("expected the bad command name echoed in stderr, got:\n%s", stderr.String())
	}
}

func TestRunHelpExitsZero(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"--help"}, &stdout, &stderr)
	if code != exitOK {
		t.Errorf("exit code = %d, want %d", code, exitOK)
	}
	if !strings.Contains(stdout.String(), "prospectctl") {
		t.Errorf("expected usage text on stdout, got:\n%s", stdout.String())
	}
}

func TestRunHealthzExitCodeSuccess(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HealthzResponse{Status: "ok", Mode: "all", Version: "v0.1.0-test"})
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	code := run([]string{"healthz", "--server", ts.URL}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr.String())
	}
	if !strings.Contains(stdout.String(), "ok") {
		t.Errorf("expected status in output, got:\n%s", stdout.String())
	}
}

func TestRunHealthzExitCodeTransportError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"healthz", "--server", "http://127.0.0.1:1"}, &stdout, &stderr)
	if code != exitAPIError {
		t.Errorf("exit code = %d, want %d", code, exitAPIError)
	}
	if stderr.String() == "" {
		t.Error("expected an error message on stderr")
	}
}

func TestRunVersionShowsClientAndServer(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(VersionResponse{Version: "v0.1.0-test", Commit: "deadbeef", Mode: "all"})
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	code := run([]string{"version", "--server", ts.URL}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr: %s)", code, exitOK, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "prospectctl") || !strings.Contains(out, "v0.1.0-test") {
		t.Errorf("expected client+server version in output, got:\n%s", out)
	}
}

func TestExitCodeForMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"nil", nil, exitOK},
		{"usage", newUsageError("bad flag"), exitUsageErr},
		{"api", &APIError{StatusCode: 500, Message: "boom"}, exitAPIError},
		{"generic", errors.New("unexpected"), exitAPIError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := exitCodeFor(tc.err); got != tc.want {
				t.Errorf("exitCodeFor(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}
