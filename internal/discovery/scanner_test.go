package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeRedfish is a minimal Redfish service: an unauthenticated ServiceRoot
// and a basic-auth-protected Systems/Managers/Chassis tree. It deliberately
// advertises no session service (Links.Sessions omitted), mirroring
// sushy-tools, so the client's session→basic-auth fallback is exercised.
func fakeRedfish(t *testing.T, wantUser, wantPass string, nSystems int) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()

	// Unauthenticated service root.
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"@odata.id":      "/redfish/v1/",
			"@odata.type":    "#ServiceRoot.v1_5_0.ServiceRoot",
			"Id":             "RootService",
			"RedfishVersion": "1.6.0",
			"UUID":           "11111111-1111-1111-1111-111111111111",
			"Systems":        map[string]string{"@odata.id": "/redfish/v1/Systems"},
			"Managers":       map[string]string{"@odata.id": "/redfish/v1/Managers"},
			"Chassis":        map[string]string{"@odata.id": "/redfish/v1/Chassis"},
		})
	})

	auth := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			u, p, ok := r.BasicAuth()
			if !ok || u != wantUser || p != wantPass {
				w.Header().Set("WWW-Authenticate", "Basic")
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}

	mux.HandleFunc("/redfish/v1/Systems", auth(func(w http.ResponseWriter, r *http.Request) {
		members := make([]map[string]string, 0, nSystems)
		for i := 1; i <= nSystems; i++ {
			members = append(members, map[string]string{"@odata.id": fmt.Sprintf("/redfish/v1/Systems/%d", i)})
		}
		writeJSON(w, map[string]any{
			"@odata.id":           "/redfish/v1/Systems",
			"Members@odata.count": nSystems,
			"Members":             members,
		})
	}))

	mux.HandleFunc("/redfish/v1/Systems/", auth(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/redfish/v1/Systems/")
		writeJSON(w, map[string]any{
			"@odata.id":    r.URL.Path,
			"Id":           id,
			"UUID":         fmt.Sprintf("uuid-%s", id),
			"Manufacturer": "ACME",
			"Model":        "Server3000",
			"SerialNumber": "SN-" + id,
			"PowerState":   "On",
			"Status":       map[string]string{"State": "Enabled", "Health": "OK"},
			"Links": map[string]any{
				"ManagedBy": []map[string]string{{"@odata.id": "/redfish/v1/Managers/" + id}},
			},
		})
	}))

	mux.HandleFunc("/redfish/v1/Managers/", auth(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/redfish/v1/Managers/")
		writeJSON(w, map[string]any{
			"@odata.id":       r.URL.Path,
			"Id":              id,
			"ManagerType":     "BMC",
			"FirmwareVersion": "2.75",
		})
	}))

	mux.HandleFunc("/redfish/v1/Chassis", auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"@odata.id":           "/redfish/v1/Chassis",
			"Members@odata.count": 0,
			"Members":             []any{},
		})
	}))

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func hostPort(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	return u.Host
}

func TestScan_UnauthProbeAndEnumeration(t *testing.T) {
	srv := fakeRedfish(t, "admin", "secret", 1)
	res, err := Scan(context.Background(), Config{
		Targets:     []string{hostPort(t, srv.URL)},
		Credentials: []Credential{{Username: "admin", Password: "secret"}},
		Timeout:     2 * time.Second,
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(res.Endpoints) != 1 {
		t.Fatalf("want 1 endpoint, got %d", len(res.Endpoints))
	}
	ep := res.Endpoints[0]
	if ep.RedfishVersion != "1.6.0" {
		t.Errorf("redfish version = %q, want 1.6.0", ep.RedfishVersion)
	}
	if ep.Scheme != "http" {
		t.Errorf("scheme = %q, want http", ep.Scheme)
	}
	if ep.WorkingCredentialIndex != 0 {
		t.Errorf("working credential index = %d, want 0", ep.WorkingCredentialIndex)
	}
	if len(ep.Systems) != 1 {
		t.Fatalf("want 1 system, got %d", len(ep.Systems))
	}
	s := ep.Systems[0]
	if s.Vendor != "ACME" || s.Model != "Server3000" || s.PowerState != "On" || s.Health != "OK" {
		t.Errorf("unexpected system data: %+v", s)
	}
	if s.BMCFirmware != "2.75" {
		t.Errorf("bmc firmware = %q, want 2.75", s.BMCFirmware)
	}
}

func TestScan_CredentialLadder(t *testing.T) {
	srv := fakeRedfish(t, "admin", "secret", 1)
	res, err := Scan(context.Background(), Config{
		Targets: []string{hostPort(t, srv.URL)},
		Credentials: []Credential{
			{Username: "admin", Password: "wrong"},  // 401 → skipped
			{Username: "admin", Password: "secret"}, // works
		},
		Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(res.Endpoints) != 1 {
		t.Fatalf("want 1 endpoint, got %d", len(res.Endpoints))
	}
	if got := res.Endpoints[0].WorkingCredentialIndex; got != 1 {
		t.Errorf("working credential index = %d, want 1 (second credential)", got)
	}
}

func TestScan_MultiSystem(t *testing.T) {
	srv := fakeRedfish(t, "admin", "secret", 3)
	res, err := Scan(context.Background(), Config{
		Targets:     []string{hostPort(t, srv.URL)},
		Credentials: []Credential{{Username: "admin", Password: "secret"}},
		Timeout:     2 * time.Second,
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(res.Endpoints) != 1 {
		t.Fatalf("want 1 endpoint, got %d", len(res.Endpoints))
	}
	if got := len(res.Endpoints[0].Systems); got != 3 {
		t.Fatalf("want 3 systems (aggregator behind one endpoint), got %d", got)
	}
	seen := map[string]bool{}
	for _, s := range res.Endpoints[0].Systems {
		seen[s.ID] = true
	}
	for _, id := range []string{"1", "2", "3"} {
		if !seen[id] {
			t.Errorf("missing system %q", id)
		}
	}
}

func TestScan_TimeoutOnDeadHost(t *testing.T) {
	// 192.0.2.1 is TEST-NET-1 (RFC 5737): routable-looking but black-holed,
	// so the TCP dial hangs until the timeout fires.
	start := time.Now()
	res, err := Scan(context.Background(), Config{
		Targets:     []string{"192.0.2.1:443"},
		Credentials: []Credential{{Username: "admin", Password: "secret"}},
		Timeout:     300 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("scan should complete cleanly on a dead host, got: %v", err)
	}
	if len(res.Endpoints) != 0 {
		t.Fatalf("want 0 endpoints for dead host, got %d", len(res.Endpoints))
	}
	if len(res.Unreachable) != 1 {
		t.Fatalf("want 1 unreachable target, got %d", len(res.Unreachable))
	}
	if elapsed > 3*time.Second {
		t.Errorf("dead-host scan took %s, expected to be bounded near the 300ms timeout", elapsed)
	}
}

func TestExpandTargets(t *testing.T) {
	got, err := expandTargets([]string{"10.0.0.0/30", "host.example:8443"}, []int{443, 8000})
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	// /30 → 2 usable hosts × 2 ports = 4, plus the explicit host:port = 5.
	if len(got) != 5 {
		t.Fatalf("want 5 targets, got %d: %v", len(got), got)
	}
}
