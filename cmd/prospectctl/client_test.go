package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestClientSendsBearerTokenWhenSet(t *testing.T) {
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HealthzResponse{Status: "ok"})
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "s3cr3t", nil)
	if _, err := c.Healthz(context.Background()); err != nil {
		t.Fatalf("Healthz: %v", err)
	}
	if want := "Bearer s3cr3t"; gotAuth != want {
		t.Errorf("Authorization header = %q, want %q", gotAuth, want)
	}
}

func TestClientOmitsAuthHeaderWhenTokenEmpty(t *testing.T) {
	var gotAuth string
	sawHeader := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		sawHeader = r.Header.Get("Authorization") != ""
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HealthzResponse{Status: "ok"})
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "", nil)
	if _, err := c.Healthz(context.Background()); err != nil {
		t.Fatalf("Healthz: %v", err)
	}
	if sawHeader {
		t.Errorf("expected no Authorization header, got %q", gotAuth)
	}
}

func TestClientNon2xxReturnsAPIError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(errorResponse{Error: "host not found"})
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "", nil)
	_, err := c.GetHost(context.Background(), uuid.New().String())
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("expected *APIError, got %T: %v", err, err)
	}
	if apiErr.StatusCode != http.StatusNotFound {
		t.Errorf("StatusCode = %d, want %d", apiErr.StatusCode, http.StatusNotFound)
	}
	if apiErr.Message != "host not found" {
		t.Errorf("Message = %q, want %q", apiErr.Message, "host not found")
	}
}

func TestClient401And403Surfaced(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(errorResponse{Error: "missing or invalid bearer token"})
			}))
			defer ts.Close()

			c := NewClient(ts.URL, "", nil)
			_, err := c.ListHosts(context.Background())
			apiErr, ok := err.(*APIError)
			if !ok {
				t.Fatalf("expected *APIError, got %T: %v", err, err)
			}
			if apiErr.StatusCode != status {
				t.Errorf("StatusCode = %d, want %d", apiErr.StatusCode, status)
			}
			if apiErr.Message != "missing or invalid bearer token" {
				t.Errorf("Message = %q, want the API's error body", apiErr.Message)
			}
			// The rendered error must be readable, not a blank/opaque wrapper.
			if got := apiErr.Error(); got == "" {
				t.Error("Error() returned empty string")
			}
		})
	}
}

func TestClientTransportErrorIsNotAPIError(t *testing.T) {
	c := NewClient("http://127.0.0.1:1", "", &http.Client{Timeout: 500 * time.Millisecond})
	_, err := c.Healthz(context.Background())
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if _, ok := err.(*APIError); ok {
		t.Errorf("expected a transport error, got *APIError: %v", err)
	}
}

func TestClientNeverSendsCredentialsAsQueryOrURL(t *testing.T) {
	var gotPath string
	var gotBody createScanRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.String()
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(Scan{ID: uuid.New(), Status: "running", StartedAt: time.Now()})
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "", nil)
	_, err := c.StartScan(context.Background(), []string{"10.0.0.0/24"}, []Credential{{Username: "admin", Password: "hunter2"}})
	if err != nil {
		t.Fatalf("StartScan: %v", err)
	}
	if gotPath != "/api/v1/scans" {
		t.Errorf("path = %q, want /api/v1/scans (credentials must never appear in the URL)", gotPath)
	}
	if gotBody.Credentials[0].Password != "hunter2" {
		t.Fatalf("server did not receive expected credential body")
	}
}

func TestCreateHostActionEnqueuesInspect(t *testing.T) {
	hostID := uuid.New()
	var gotPath, gotBody, gotMethod string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotBody = body["type"]
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(Action{ID: uuid.New(), HostID: hostID, Type: "inspect", Status: "queued"})
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "", nil)
	a, err := c.CreateHostAction(context.Background(), hostID.String(), "inspect")
	if err != nil {
		t.Fatalf("CreateHostAction: %v", err)
	}
	if want := "/api/v1/hosts/" + hostID.String() + "/actions"; gotPath != want {
		t.Errorf("path = %q, want %q", gotPath, want)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotBody != "inspect" {
		t.Errorf("request body type = %q, want %q", gotBody, "inspect")
	}
	if a.Status != "queued" {
		t.Errorf("returned status = %q, want queued", a.Status)
	}
}

func TestWaitForActionStopsAtTerminalStatus(t *testing.T) {
	actionID := uuid.New()
	hostID := uuid.New()
	// First two GETs return "running", the third returns "succeeded" with a
	// step log — the wait loop must stop and surface the final action.
	gets := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets++
		w.Header().Set("Content-Type", "application/json")
		switch {
		case gets < 3:
			_ = json.NewEncoder(w).Encode(Action{ID: actionID, HostID: hostID, Type: "inspect", Status: "running"})
		default:
			_ = json.NewEncoder(w).Encode(Action{
				ID: actionID, HostID: hostID, Type: "inspect", Status: "succeeded",
				Steps: []ActionStep{{At: time.Now(), Step: "await-manifest", Detail: "manifest recorded"}},
			})
		}
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "", nil)
	var polls int
	final, err := c.WaitForAction(context.Background(), actionID.String(), 1*time.Millisecond, func(Action) { polls++ })
	if err != nil {
		t.Fatalf("WaitForAction: %v", err)
	}
	if final.Status != "succeeded" {
		t.Errorf("final status = %q, want succeeded", final.Status)
	}
	if len(final.Steps) != 1 || final.Steps[0].Step != "await-manifest" {
		t.Errorf("steps = %+v, want one await-manifest step", final.Steps)
	}
	if polls < 3 {
		t.Errorf("onPoll called %d times, want >= 3", polls)
	}
}
