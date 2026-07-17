package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthzHandler(t *testing.T) {
	cfg := Config{Mode: "all", Version: "v0.1.0-test", Commit: "deadbeef"}
	r := Router(cfg)

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rec.Code)
	}

	var got healthzResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decoding response body: %v", err)
	}

	want := healthzResponse{Status: "ok", Mode: "all", Version: "v0.1.0-test"}
	if got != want {
		t.Fatalf("healthz response = %+v, want %+v", got, want)
	}

	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
}

func TestVersionHandler(t *testing.T) {
	cfg := Config{Mode: "server", Version: "v0.1.0-test", Commit: "deadbeef"}
	r := Router(cfg)

	req := httptest.NewRequest(http.MethodGet, "/version", nil)
	rec := httptest.NewRecorder()

	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rec.Code)
	}

	var got versionResponse
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decoding response body: %v", err)
	}

	want := versionResponse{Version: "v0.1.0-test", Commit: "deadbeef", Mode: "server"}
	if got != want {
		t.Fatalf("version response = %+v, want %+v", got, want)
	}
}

func TestHealthzHandlerNotFoundForUnknownRoute(t *testing.T) {
	r := Router(Config{Mode: "all", Version: "dev"})

	req := httptest.NewRequest(http.MethodGet, "/does-not-exist", nil)
	rec := httptest.NewRecorder()

	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected status %d, got %d", http.StatusNotFound, rec.Code)
	}
}
