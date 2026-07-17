package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

// healthzResponse is the body returned by GET /healthz.
type healthzResponse struct {
	Status  string `json:"status"`
	Mode    string `json:"mode"`
	Version string `json:"version"`
}

// healthzHandler reports liveness plus enough identity (mode, version) for
// an operator or LB to tell which build/role answered.
func healthzHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, healthzResponse{
			Status:  "ok",
			Mode:    cfg.Mode,
			Version: cfg.Version,
		})
	}
}

// versionResponse is the body returned by GET /version.
type versionResponse struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Mode    string `json:"mode"`
}

// versionHandler reports full build identity, separate from healthz so
// monitoring can poll the cheap endpoint without the extra fields.
func versionHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, versionResponse{
			Version: cfg.Version,
			Commit:  cfg.Commit,
			Mode:    cfg.Mode,
		})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// requestLogger is a minimal structured-logging middleware built on
// log/slog, matching the stdlib-first posture in docs/02-architecture.md §8.
func requestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(ww, r)
			logger.Info("http_request",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", ww.status),
				slog.Duration("duration", time.Since(start)),
			)
		})
	}
}

// statusRecorder captures the response status code for logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}
