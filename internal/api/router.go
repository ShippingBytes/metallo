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

	return r
}
