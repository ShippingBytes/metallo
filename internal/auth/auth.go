package auth

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/shippingbytes/metallo/internal/store"
)

// Role is a Metallo authorization role. Phase 1 ships exactly two
// (docs/03-roadmap.md Phase 1: "two roles (viewer/admin)"); custom roles and
// scopes are Phase 4.
type Role string

const (
	// RoleNone is the absence of any recognized role: authenticated but not
	// authorized for anything. Treated as a 403.
	RoleNone Role = ""
	// RoleViewer may perform safe (read-only) requests only.
	RoleViewer Role = "viewer"
	// RoleAdmin may perform any request.
	RoleAdmin Role = "admin"
	// RoleInspection is the pseudo-role stamped on a token-authenticated
	// POST /api/v1/inspections (the ramdisk agent). It is never assigned to a
	// human and never passes the RBAC chokepoint — the inspection route is
	// gated by the token middleware instead.
	RoleInspection Role = "inspection"
)

// Principal is the authenticated identity for one request, resolved once by
// the middleware and read from the request context by audit and handlers.
type Principal struct {
	Subject   string   `json:"sub"`
	Email     string   `json:"email"`
	Groups    []string `json:"groups,omitempty"`
	Role      Role     `json:"role"`
	Anonymous bool     `json:"anonymous,omitempty"` // --auth=disabled admin
}

// Name returns the stable string used for audit `principal`: the email when
// present (what an operator recognizes), else the subject, else a placeholder.
func (p *Principal) Name() string {
	switch {
	case p == nil:
		return "unknown"
	case p.Email != "":
		return p.Email
	case p.Subject != "":
		return p.Subject
	case p.Anonymous:
		return "anonymous"
	default:
		return "unknown"
	}
}

type principalCtxKey struct{}

// WithPrincipal returns ctx carrying p.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

// PrincipalFromContext returns the request principal, or (nil, false) if none
// was set (e.g. an unauthenticated path).
func PrincipalFromContext(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(principalCtxKey{}).(*Principal)
	return p, ok
}

// AuditStore is the slice of the store the audit middleware writes through.
// *store.Store satisfies it directly.
type AuditStore interface {
	InsertAuditEntry(ctx context.Context, p store.InsertAuditEntryParams) (store.AuditEntry, error)
}

// InspectionTokenStore is the slice of the store the inspection-token
// middleware reads through. *store.Store satisfies it directly.
type InspectionTokenStore interface {
	ConsumeInspectionToken(ctx context.Context, plaintext string) (store.InspectionToken, error)
}

// Config configures the Authenticator. cmd/metallod populates it from flags
// and env.
type Config struct {
	// Disabled is the --auth=disabled escape hatch: every request runs as an
	// anonymous admin. When true, Issuer/ClientID/etc. are ignored.
	Disabled bool

	// Issuer is the OIDC issuer URL (--oidc-issuer). Required unless Disabled.
	Issuer string
	// ClientID is the public OAuth client the UI and CLI use (default
	// "metallo-ui"). It is the expected audience of verified id_tokens.
	ClientID string
	// ClientSecret is empty for a public (PKCE) client, which is the default.
	ClientSecret string
	// RedirectURL is the absolute /callback URL registered with the issuer.
	RedirectURL string

	// Roles maps issuer identities (groups, and — for IdPs whose local
	// connector emits no groups, like dex static passwords — emails) to roles.
	Roles RoleMapper

	// AdminPaths are path prefixes that require the admin role even for read
	// (GET) requests — the audit log, for example. Keeping this list here (fed
	// by cmd/metallod's route wiring) rather than in per-handler checks
	// preserves the single-chokepoint rule while still letting a few reads be
	// admin-only (docs task: "GET /api/v1/audit (admin ...)").
	AdminPaths []string

	// SessionKey seeds the AES-GCM key that seals browser session cookies.
	// Empty => a random key is generated and a warning is logged (sessions do
	// not survive a restart).
	SessionKey string
	// SecureCookies sets the Secure flag on issued cookies. Left false for the
	// http:// dev lab; production over TLS sets it true.
	SecureCookies bool

	// Logger is used for startup warnings and auth-flow errors.
	Logger *slog.Logger

	// now is injected by tests; defaults to time.Now.
	now func() time.Time
}

// Authenticator holds the verified, wired auth machinery: the JWT verifier,
// the OAuth2/OIDC config for the browser flow, the session cookie codec, and
// the role mapper. It is safe for concurrent use.
type Authenticator struct {
	disabled   bool
	roles      RoleMapper
	adminPaths []string
	verifier   TokenVerifier
	oauth      oauthFlow
	session    *sessionCodec
	secure     bool
	logger     *slog.Logger
	now        func() time.Time
}

// New builds an Authenticator from cfg. In enabled mode it contacts the OIDC
// issuer (Issuer must be reachable) to discover endpoints and the JWKS. In
// disabled mode it wires only the anonymous-admin path and touches no network.
func New(ctx context.Context, cfg Config) (*Authenticator, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := cfg.now
	if nowFn == nil {
		nowFn = time.Now
	}

	a := &Authenticator{
		disabled:   cfg.Disabled,
		roles:      cfg.Roles,
		adminPaths: cfg.AdminPaths,
		secure:     cfg.SecureCookies,
		logger:     logger,
		now:        nowFn,
	}

	if cfg.Disabled {
		logger.Warn("AUTH DISABLED: every request runs as an anonymous admin — never do this outside a lab (--auth=disabled)")
		return a, nil
	}

	if cfg.Issuer == "" {
		return nil, fmt.Errorf("auth: --oidc-issuer is required when auth is enabled (or pass --auth=disabled for a lab)")
	}

	sess, err := newSessionCodec(cfg.SessionKey, logger)
	if err != nil {
		return nil, fmt.Errorf("auth: session codec: %w", err)
	}
	a.session = sess

	prov, err := newOIDCProvider(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}
	a.verifier = prov.verifier
	a.oauth = prov.flow

	return a, nil
}

// Enabled reports whether real authentication is enforced (false under
// --auth=disabled).
func (a *Authenticator) Enabled() bool { return !a.disabled }

// randToken returns n bytes of URL-safe randomness as a string, for session
// state/nonce values and inspection tokens.
func randToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64URL(b), nil
}

// clearCookie writes an immediately-expired cookie of the given name.
func (a *Authenticator) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   a.secure,
		SameSite: http.SameSiteLaxMode,
	})
}
