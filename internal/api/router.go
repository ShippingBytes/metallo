package api

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Config carries the values route handlers need at registration time.
// It is intentionally small today; it grows as the API surface does
// (store handles, RBAC middleware, etc. per docs/02-architecture.md §6).
type Config struct {
	// Mode is the running prospectd mode: "server", "agent", or "all".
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
}

// Router builds the top-level chi.Router for prospectd. cmd/prospectd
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

	r.Get("/healthz", healthzHandler(cfg))
	r.Get("/version", versionHandler(cfg))

	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/hosts", listHostsHandler(cfg))
		r.Get("/hosts/{id}", getHostHandler(cfg))
		r.Get("/hosts/{id}/snapshots", listHostSnapshotsHandler(cfg))
		r.Get("/scans", listScansHandler(cfg))
		r.Get("/scans/{id}", getScanHandler(cfg))
		r.Post("/scans", createScanHandler(cfg))
		r.Post("/inspections", createInspectionHandler(cfg))
	})

	if cfg.UI != nil {
		// Mount at "/" so the UI owns every path not claimed by a more
		// specific route above. chi matches static segments before this
		// wildcard, so the API surface keeps priority.
		r.Mount("/", cfg.UI)
	}

	return r
}
