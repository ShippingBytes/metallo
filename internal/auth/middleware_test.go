package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gianarb/prospect/internal/store"
)

// fakeVerifier resolves a raw token to preset claims, or an error.
type fakeVerifier struct {
	claims map[string]*Claims
}

func (f fakeVerifier) Verify(_ context.Context, raw string) (*Claims, error) {
	if c, ok := f.claims[raw]; ok {
		return c, nil
	}
	return nil, errors.New("bad token")
}

// fakeAuditStore records audit writes in memory.
type fakeAuditStore struct {
	mu      sync.Mutex
	entries []store.InsertAuditEntryParams
}

func (f *fakeAuditStore) InsertAuditEntry(_ context.Context, p store.InsertAuditEntryParams) (store.AuditEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = append(f.entries, p)
	return store.AuditEntry{}, nil
}

func (f *fakeAuditStore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.entries)
}

// fakeTokenStore is a single-use in-memory inspection token store.
type fakeTokenStore struct {
	mu    sync.Mutex
	valid map[string]bool
}

func (f *fakeTokenStore) ConsumeInspectionToken(_ context.Context, plaintext string) (store.InspectionToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.valid[plaintext] {
		f.valid[plaintext] = false // single-use
		return store.InspectionToken{CreatedBy: "admin@prospect.lab"}, nil
	}
	return store.InspectionToken{}, store.ErrTokenInvalid
}

// testAuth builds an enabled Authenticator with an injected verifier — no live
// issuer, no network. The role mapper maps two lab emails.
func testAuth(t *testing.T, verifier TokenVerifier) *Authenticator {
	t.Helper()
	codec, err := newSessionCodec("unit-test-key", nil)
	if err != nil {
		t.Fatalf("newSessionCodec: %v", err)
	}
	return &Authenticator{
		verifier:   verifier,
		session:    codec,
		roles:      RoleMapper{AdminEmails: []string{"admin@prospect.lab"}, ViewerEmails: []string{"viewer@prospect.lab"}},
		adminPaths: []string{"/api/v1/audit"},
		now:        time.Now,
	}
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
}

func TestMiddlewareRBACMatrix(t *testing.T) {
	verifier := fakeVerifier{claims: map[string]*Claims{
		"admin-tok":  {Subject: "a", Email: "admin@prospect.lab"},
		"viewer-tok": {Subject: "v", Email: "viewer@prospect.lab"},
		"norole-tok": {Subject: "n", Email: "nobody@prospect.lab"},
	}}
	a := testAuth(t, verifier)
	h := a.Middleware(okHandler())

	cases := []struct {
		name   string
		token  string
		method string
		path   string
		want   int
	}{
		{"admin GET hosts", "admin-tok", http.MethodGet, "/api/v1/hosts", http.StatusOK},
		{"admin POST scans", "admin-tok", http.MethodPost, "/api/v1/scans", http.StatusOK},
		{"admin GET audit", "admin-tok", http.MethodGet, "/api/v1/audit", http.StatusOK},
		{"viewer GET hosts", "viewer-tok", http.MethodGet, "/api/v1/hosts", http.StatusOK},
		{"viewer POST scans forbidden", "viewer-tok", http.MethodPost, "/api/v1/scans", http.StatusForbidden},
		{"viewer GET audit forbidden (admin path)", "viewer-tok", http.MethodGet, "/api/v1/audit", http.StatusForbidden},
		{"viewer DELETE forbidden", "viewer-tok", http.MethodDelete, "/api/v1/hosts/1", http.StatusForbidden},
		{"norole GET forbidden", "norole-tok", http.MethodGet, "/api/v1/hosts", http.StatusForbidden},
		{"bad token API unauthorized", "garbage", http.MethodGet, "/api/v1/hosts", http.StatusUnauthorized},
		{"no token API unauthorized", "", http.MethodGet, "/api/v1/hosts", http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestMiddlewareUIRedirectAndSession(t *testing.T) {
	a := testAuth(t, fakeVerifier{claims: map[string]*Claims{}})
	h := a.Middleware(okHandler())

	// Unauthenticated UI path redirects to /login (not a 401).
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
		t.Fatalf("unauth UI: status=%d loc=%q, want 302 -> /login", rec.Code, rec.Header().Get("Location"))
	}

	// A valid session cookie authenticates the UI request.
	sealed, err := a.session.seal(session{Subject: "v", Email: "viewer@prospect.lab", Role: RoleViewer, Expiry: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sealed})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("session UI: status=%d, want 200", rec.Code)
	}

	// An expired session cookie is rejected (redirect).
	expired, _ := a.session.seal(session{Subject: "v", Role: RoleViewer, Expiry: time.Now().Add(-time.Minute).Unix()})
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: expired})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("expired session: status=%d, want 302", rec.Code)
	}
}

func TestMiddlewareDisabledIsAnonymousAdmin(t *testing.T) {
	a := &Authenticator{disabled: true, now: time.Now}
	var gotPrincipal *Principal
	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPrincipal, _ = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/scans", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("disabled POST: status=%d, want 200", rec.Code)
	}
	if gotPrincipal == nil || gotPrincipal.Role != RoleAdmin || !gotPrincipal.Anonymous {
		t.Fatalf("disabled principal = %+v, want anonymous admin", gotPrincipal)
	}
}

func TestMiddlewareExemptPaths(t *testing.T) {
	a := testAuth(t, fakeVerifier{})
	h := a.Middleware(okHandler())
	for _, p := range []string{"/healthz", "/version", "/login", "/callback", "/logout", "/static/htmx.min.js"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("exempt path %s: status=%d, want 200 (no auth)", p, rec.Code)
		}
	}
}

func TestAuditMiddlewareWrites(t *testing.T) {
	verifier := fakeVerifier{claims: map[string]*Claims{"admin-tok": {Subject: "a", Email: "admin@prospect.lab"}}}
	a := testAuth(t, verifier)
	audit := &fakeAuditStore{}

	// chokepoint sets the principal; audit records the mutating call.
	handler := a.Middleware(a.AuditMiddleware(audit)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetAuditDetail(r.Context(), []byte(`{"targets":2}`))
		w.WriteHeader(http.StatusCreated)
	})))

	// A GET is not audited.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", nil)
	req.Header.Set("Authorization", "Bearer admin-tok")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if audit.count() != 0 {
		t.Fatalf("GET produced %d audit entries, want 0", audit.count())
	}

	// A POST is audited with principal, status, and detail.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/scans", nil)
	req.Header.Set("Authorization", "Bearer admin-tok")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if audit.count() != 1 {
		t.Fatalf("POST produced %d audit entries, want 1", audit.count())
	}
	e := audit.entries[0]
	if e.Principal != "admin@prospect.lab" || e.Role != string(RoleAdmin) || e.Method != http.MethodPost || e.Status != http.StatusCreated {
		t.Fatalf("audit entry = %+v, unexpected", e)
	}
	if string(e.Detail) != `{"targets":2}` {
		t.Fatalf("audit detail = %s, want the summary set by the handler", e.Detail)
	}
}

func TestInspectionTokenMiddleware(t *testing.T) {
	a := testAuth(t, fakeVerifier{})
	ts := &fakeTokenStore{valid: map[string]bool{"good-token": true}}

	var reached bool
	var principal *Principal
	h := a.InspectionTokenMiddleware(ts)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		principal, _ = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusAccepted)
	}))

	// Missing header -> 401.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/inspections", nil))
	if rec.Code != http.StatusUnauthorized || reached {
		t.Fatalf("missing token: status=%d reached=%v, want 401 not reached", rec.Code, reached)
	}

	// Valid token -> reaches handler with an inspection principal.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inspections", nil)
	req.Header.Set("X-Prospect-Token", "good-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || !reached {
		t.Fatalf("valid token: status=%d reached=%v, want 202 reached", rec.Code, reached)
	}
	if principal == nil || principal.Role != RoleInspection || principal.Email != "admin@prospect.lab" {
		t.Fatalf("inspection principal = %+v, want RoleInspection created_by admin@prospect.lab", principal)
	}

	// Single-use: the same token is now spent -> 401.
	reached = false
	req = httptest.NewRequest(http.MethodPost, "/api/v1/inspections", nil)
	req.Header.Set("X-Prospect-Token", "good-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || reached {
		t.Fatalf("reused token: status=%d reached=%v, want 401 not reached", rec.Code, reached)
	}
}
