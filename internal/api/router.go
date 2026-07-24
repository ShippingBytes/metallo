package api

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/shippingbytes/metallo/internal/auth"
	"github.com/shippingbytes/metallo/internal/observability"
)

// Config carries the values route handlers need at registration time.
// It is intentionally small today; it grows as the API surface does
// (store handles, RBAC middleware, etc. per docs/02-architecture.md §6).
type Config struct {
	// Mode is the running metallod mode: "server", "agent", or "all".
	Mode string
	// Version is the build version string reported by GET /healthz and
	// GET /version (see internal/version).
	Version string
	// Commit is the build commit reported by GET /version.
	Commit string
	// Logger is used for request-scoped logging middleware. If nil, the
	// default slog logger is used.
	Logger *slog.Logger
	// Store backs the /api/v1/hosts and /api/v1/scans routes. If nil, those
	// routes respond 500 "store not wired" rather than panicking — /healthz
	// and /version keep working regardless.
	Store Store
	// Runner executes POST /api/v1/scans in the background. If nil, that
	// route responds 501 "scanner not wired".
	Runner ScanRunner
	// UI, when non-nil, is mounted at the root so the server-rendered htmx
	// operator UI (internal/ui) is served alongside the JSON API. The
	// specific API routes (/healthz, /version, /api/v1/...) are matched
	// first; everything else falls through to this handler. Left nil (e.g.
	// in agent mode or tests), unmatched routes 404 as before.
	UI http.Handler
	// Auth, when non-nil, installs the single RBAC chokepoint + audit
	// middleware (docs/02-architecture.md §6) over the API and UI, mounts the
	// OIDC login/callback/logout endpoints, and gates POST
	// /api/v1/inspections on an inspection token. Left nil (tests), the API
	// is served open — cmd/metallod always sets it (auth on by default).
	Auth *auth.Authenticator
	// BootAssets, when non-nil, is the action engine's per-action boot-asset
	// handler (internal/actions.Engine.BootAssetsHandler), mounted at /boot/
	// OUTSIDE the OIDC chokepoint: BMCs fetch ISOs and ramdisk agents fetch
	// seed tars with no user identity — each asset URL carries an
	// unguessable per-action secret instead (the interim for docs/02 §6's
	// short-lived signed URLs).
	BootAssets http.Handler
	// Metrics, when non-nil, lets handlers record application metrics
	// (docs/02-architecture.md §7) — today the inspections-received counter.
	Metrics *observability.AppMetrics
}

// Router builds the top-level chi.Router for metallod. cmd/metallod
// mounts this directly on the HTTP server; all route registration for the
// binary lives in this package (see doc.go).
func Router(cfg Config) http.Handler {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(requestLogger(logger))

	// Always-open: liveness/version stay unauthenticated (docs task).
	r.Get("/healthz", healthzHandler(cfg))
	r.Get("/version", versionHandler(cfg))

	// OIDC browser flow endpoints (themselves unauthenticated).
	if cfg.Auth != nil {
		r.Get("/login", cfg.Auth.LoginHandler())
		r.Get("/callback", cfg.Auth.CallbackHandler(cfg.Store))
		r.Get("/logout", cfg.Auth.LogoutHandler(cfg.Store))
		r.Post("/logout", cfg.Auth.LogoutHandler(cfg.Store))
	}

	// POST /api/v1/inspections is gated by a single-use inspection token, not
	// OIDC (the ramdisk agent has no user identity), so it sits in its own
	// group with the token middleware — but is still audited.
	r.Group(func(r chi.Router) {
		if cfg.Auth != nil {
			r.Use(cfg.Auth.InspectionTokenMiddleware(cfg.Store))
			r.Use(cfg.Auth.AuditMiddleware(cfg.Store))
		}
		r.Post("/api/v1/inspections", createInspectionHandler(cfg))
	})

	// The provisioning-contract machine surface (docs/notes/
	// provisioning-contract.md): status reports authenticated by the
	// per-action boot token inside the handler (multi-use per action, so the
	// single-use inspection middleware doesn't fit), and the engine's boot
	// assets addressed by per-action secrets. Machine telemetry, not
	// operator mutations — deliberately outside the audit middleware.
	r.Post("/api/v1/provisions/{id}/status", provisionReportHandler(cfg))
	if cfg.BootAssets != nil {
		r.Mount("/boot", http.StripPrefix("/boot", cfg.BootAssets))
	}

	// Everything else flows through the one RBAC chokepoint + audit.
	r.Group(func(r chi.Router) {
		if cfg.Auth != nil {
			r.Use(cfg.Auth.Middleware)
			r.Use(cfg.Auth.AuditMiddleware(cfg.Store))
		}

		r.Route("/api/v1", func(r chi.Router) {
			r.Get("/hosts", listHostsHandler(cfg))
			r.Get("/hosts/{id}", getHostHandler(cfg))
			r.Delete("/hosts/{id}", deleteHostHandler(cfg))
			r.Patch("/hosts/{id}", patchHostHandler(cfg))
			r.Patch("/hosts/{id}/labels", patchHostLabelsHandler(cfg))
			r.Get("/hosts/{id}/snapshots", listHostSnapshotsHandler(cfg))
			r.Get("/hosts/{id}/actions", listHostActionsHandler(cfg))
			r.Post("/hosts/{id}/actions", createHostActionHandler(cfg))
			r.Get("/scans", listScansHandler(cfg))
			r.Get("/scans/{id}", getScanHandler(cfg))
			r.Post("/scans", createScanHandler(cfg))
			r.Get("/audit", listAuditHandler(cfg))
			r.Post("/inspection-tokens", createInspectionTokenHandler(cfg))

			// Phase 3: profiles, placement rules (+ fleet dry-run), actions.
			r.Get("/profiles", listProfilesHandler(cfg))
			r.Post("/profiles", createProfileHandler(cfg))
			r.Get("/profiles/{id}", getProfileHandler(cfg))
			r.Put("/profiles/{id}", updateProfileHandler(cfg))
			r.Delete("/profiles/{id}", deleteProfileHandler(cfg))
			r.Get("/rules", listRulesHandler(cfg))
			r.Post("/rules", createRuleHandler(cfg))
			r.Post("/rules/dry-run", dryRunRulesHandler(cfg))
			r.Get("/rules/{id}", getRuleHandler(cfg))
			r.Put("/rules/{id}", updateRuleHandler(cfg))
			r.Delete("/rules/{id}", deleteRuleHandler(cfg))
			r.Get("/actions", listActionsHandler(cfg))
			r.Get("/actions/{id}", getActionHandler(cfg))
		})

		if cfg.UI != nil {
			// Mount at "/" so the UI owns every path not claimed by a more
			// specific route above. chi matches static segments before this
			// wildcard, so the API surface keeps priority.
			r.Mount("/", cfg.UI)
		}
	})

	return r
}
