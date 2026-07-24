package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/shippingbytes/metallo/internal/store"
)

// exemptPrefixes are paths that never require authentication: liveness/version
// probes, the OIDC login dance, and static UI assets (needed to render the
// login page). Everything else flows through the chokepoint.
var exemptPrefixes = []string{
	"/healthz",
	"/version",
	"/login",
	"/callback",
	"/logout",
	"/static/",
}

func isExempt(path string) bool {
	for _, p := range exemptPrefixes {
		if path == p || strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// isAdminPath reports whether path requires the admin role regardless of
// method (e.g. the audit log).
func (a *Authenticator) isAdminPath(path string) bool {
	for _, p := range a.adminPaths {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// isAPIPath reports whether a path is part of the JSON API (401/403 as JSON)
// vs the browser UI (redirect to /login, HTML 403).
func isAPIPath(path string) bool {
	return strings.HasPrefix(path, "/api/")
}

// isWriteMethod reports whether a method mutates state (everything but the safe
// read methods). Viewers may only issue read methods.
func isWriteMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// Middleware is the single RBAC chokepoint (docs/02-architecture.md §6:
// "Enforced in one middleware chokepoint, never in handlers"). It:
//
//  1. lets exempt paths through untouched;
//  2. under --auth=disabled, injects an anonymous-admin principal;
//  3. otherwise authenticates via bearer JWT (API) or session cookie (UI),
//     resolves a role, and rejects unauthenticated requests (401 JSON / login
//     redirect);
//  4. enforces the viewer-reads-only / admin-anything rule (403 on violation).
//
// Handlers downstream never re-check: a request that reaches them is already
// authorized for its method.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isExempt(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		if a.disabled {
			p := &Principal{Subject: "anonymous", Role: RoleAdmin, Anonymous: true}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
			return
		}

		p, err := a.authenticate(r)
		if err != nil {
			a.denyUnauthenticated(w, r, err)
			return
		}

		if p.Role != RoleAdmin && p.Role != RoleViewer {
			// Authenticated but mapped to no role at all: nothing is allowed.
			a.denyForbidden(w, r, p)
			return
		}
		if (isWriteMethod(r.Method) || a.isAdminPath(r.URL.Path)) && p.Role != RoleAdmin {
			a.denyForbidden(w, r, p)
			return
		}

		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
	})
}

// errNoCredentials is the sentinel for a request that presented no usable
// bearer token or session.
var errNoCredentials = errors.New("no credentials")

// authenticate resolves the principal from a bearer token (preferred, for API
// clients) or a session cookie (UI), returning errNoCredentials when neither
// is present/valid.
func (a *Authenticator) authenticate(r *http.Request) (*Principal, error) {
	if bearer := bearerToken(r); bearer != "" {
		claims, err := a.verifier.Verify(r.Context(), bearer)
		if err != nil {
			return nil, err
		}
		role := a.roles.Resolve(claims.Email, claims.Groups)
		return &Principal{
			Subject: claims.Subject,
			Email:   claims.Email,
			Groups:  claims.Groups,
			Role:    role,
		}, nil
	}

	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		s, err := a.session.decodeSession(c.Value, a.now())
		if err != nil {
			return nil, err
		}
		return &Principal{
			Subject: s.Subject,
			Email:   s.Email,
			Groups:  s.Groups,
			Role:    s.Role,
		}, nil
	}

	return nil, errNoCredentials
}

// bearerToken extracts a token from the Authorization: Bearer header.
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}

func (a *Authenticator) denyUnauthenticated(w http.ResponseWriter, r *http.Request, err error) {
	if a.logger != nil && !errors.Is(err, errNoCredentials) {
		a.logger.Debug("auth rejected request", slog.String("path", r.URL.Path), slog.String("error", err.Error()))
	}
	if isAPIPath(r.URL.Path) {
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	http.Redirect(w, r, "/login", http.StatusFound)
}

func (a *Authenticator) denyForbidden(w http.ResponseWriter, r *http.Request, p *Principal) {
	if a.logger != nil {
		a.logger.Info("auth denied (insufficient role)",
			slog.String("principal", p.Name()),
			slog.String("role", string(p.Role)),
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
		)
	}
	if isAPIPath(r.URL.Path) {
		writeJSONError(w, http.StatusForbidden, "forbidden: this action requires the admin role")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte("<h1>403 Forbidden</h1><p>This action requires the admin role.</p>"))
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// --- Audit middleware ---

// auditDetail is a per-request, mutable holder handlers use to attach a
// route-specific, secret-free summary (e.g. scan target count) that the audit
// middleware persists. It is set into the context by AuditMiddleware before the
// handler runs.
type auditDetail struct {
	detail json.RawMessage
}

type auditDetailCtxKey struct{}

// SetAuditDetail attaches a JSON summary to the current request's audit entry.
// Handlers must pass only non-sensitive, aggregate data (counts, ids) — never
// request bodies or credentials (docs/02-architecture.md §6).
func SetAuditDetail(ctx context.Context, detail json.RawMessage) {
	if h, ok := ctx.Value(auditDetailCtxKey{}).(*auditDetail); ok {
		h.detail = detail
	}
}

// AuditMiddleware records every mutating request (POST/PUT/PATCH/DELETE) —
// API and UI alike — into the audit log with the resolved principal, role, and
// response status. Read requests are not audited (the log is a record of
// change, not access). It runs inside the chokepoint so the principal is
// already in context.
func (a *Authenticator) AuditMiddleware(st AuditStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !isWriteMethod(r.Method) {
				next.ServeHTTP(w, r)
				return
			}

			holder := &auditDetail{}
			ctx := context.WithValue(r.Context(), auditDetailCtxKey{}, holder)
			rec := &statusCapture{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r.WithContext(ctx))

			p, _ := PrincipalFromContext(ctx)
			principal, role := "unknown", ""
			if p != nil {
				principal, role = p.Name(), string(p.Role)
			}

			if _, err := st.InsertAuditEntry(context.WithoutCancel(ctx), store.InsertAuditEntryParams{
				Principal: principal,
				Role:      role,
				Method:    r.Method,
				Path:      r.URL.Path,
				Status:    rec.status,
				Detail:    holder.detail,
			}); err != nil && a.logger != nil {
				a.logger.Error("audit write failed",
					slog.String("path", r.URL.Path),
					slog.String("error", err.Error()),
				)
			}
		})
	}
}

// RecordEvent writes a standalone audit entry for a non-HTTP-mutation event —
// login and logout (docs task: "Also audit login/logout events"). status is a
// synthetic 200 for success.
func (a *Authenticator) RecordEvent(ctx context.Context, st AuditStore, principal, role, event string, status int) {
	if st == nil {
		return
	}
	if _, err := st.InsertAuditEntry(context.WithoutCancel(ctx), store.InsertAuditEntryParams{
		Principal: principal,
		Role:      role,
		Method:    "EVENT",
		Path:      event,
		Status:    status,
	}); err != nil && a.logger != nil {
		a.logger.Error("audit event write failed", slog.String("event", event), slog.String("error", err.Error()))
	}
}

// statusCapture records the response status code for the audit entry.
type statusCapture struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusCapture) WriteHeader(code int) {
	if !s.wroteHeader {
		s.status = code
		s.wroteHeader = true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusCapture) Write(b []byte) (int, error) {
	if !s.wroteHeader {
		s.wroteHeader = true
	}
	return s.ResponseWriter.Write(b)
}

// --- Inspection-token middleware ---

// InspectionTokenMiddleware gates POST /api/v1/inspections on a valid,
// unexpired, single-use token presented in X-Metallo-Token (minted via POST
// /api/v1/inspection-tokens). It is independent of OIDC: the ramdisk agent has
// no user identity. On success it stamps a RoleInspection principal so the
// audit middleware attributes the call to the token's creator.
//
// When auth is disabled the token check is skipped (anonymous-admin lab),
// matching the rest of the escape hatch.
func (a *Authenticator) InspectionTokenMiddleware(st InspectionTokenStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if a.disabled {
				p := &Principal{Subject: "inspection", Role: RoleInspection, Anonymous: true}
				next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
				return
			}

			token := strings.TrimSpace(r.Header.Get("X-Metallo-Token"))
			if token == "" {
				writeJSONError(w, http.StatusUnauthorized, "inspection token required (X-Metallo-Token)")
				return
			}
			tok, err := st.ConsumeInspectionToken(r.Context(), token)
			if err != nil {
				if a.logger != nil && !errors.Is(err, store.ErrTokenInvalid) {
					a.logger.Error("inspection token check failed", slog.String("error", err.Error()))
				}
				writeJSONError(w, http.StatusUnauthorized, "invalid or expired inspection token")
				return
			}
			p := &Principal{Subject: "inspection-token", Email: tok.CreatedBy, Role: RoleInspection}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
		})
	}
}
