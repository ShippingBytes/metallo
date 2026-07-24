package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/auth"
	"github.com/shippingbytes/metallo/internal/store"
)

// listScansHandler handles GET /api/v1/scans.
func listScansHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}

		scans, err := cfg.Store.ListScans(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "listing scans: "+err.Error())
			return
		}
		if scans == nil {
			scans = []store.Scan{}
		}
		writeJSON(w, http.StatusOK, scans)
	}
}

// getScanHandler handles GET /api/v1/scans/{id}.
func getScanHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}

		id, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid scan id: "+err.Error())
			return
		}

		scan, err := cfg.Store.GetScan(r.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "scan not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "getting scan: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, scan)
	}
}

// createScanCredential mirrors Credential's JSON shape for request decoding.
type createScanCredential struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// createScanRequest is the body of POST /api/v1/scans. Credentials are
// decoded into memory only for the duration of this request/goroutine —
// never written to the store or to logs.
type createScanRequest struct {
	Targets     []string               `json:"targets"`
	Credentials []createScanCredential `json:"credentials"`
}

// Scan-creation errors returned by StartScan so callers (the JSON handler
// and the htmx UI form handler) can map them to the right HTTP status
// without re-implementing the validation.
var (
	// ErrStoreNotWired is returned when no Store is configured.
	ErrStoreNotWired = errors.New("store not wired")
	// ErrNoTargets is returned when the request supplies no targets.
	ErrNoTargets = errors.New("targets: at least one required")
	// ErrRunnerNotWired is returned when no ScanRunner is configured.
	ErrRunnerNotWired = errors.New("scanner not wired")
)

// StartScan is the single scan-creation code path shared by the JSON API and
// the htmx UI: it validates, creates the scan row in status "running", and —
// once the row exists — launches the ScanRunner in a detached goroutine that
// outlives the request. It returns as soon as the row is created; callers
// only differ in how they decode the request and render the created scan.
func StartScan(ctx context.Context, cfg Config, targets []string, creds []Credential) (store.Scan, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	if cfg.Store == nil {
		return store.Scan{}, ErrStoreNotWired
	}
	if len(targets) == 0 {
		return store.Scan{}, ErrNoTargets
	}
	if cfg.Runner == nil {
		return store.Scan{}, ErrRunnerNotWired
	}

	scan, err := cfg.Store.CreateScan(ctx, targets)
	if err != nil {
		return store.Scan{}, fmt.Errorf("creating scan: %w", err)
	}

	// Audit summary for this mutating call: aggregate counts only, never the
	// target strings or credential values (docs/02-architecture.md §6). Shared
	// by the JSON API and the htmx UI, both of which funnel through here.
	if detail, mErr := json.Marshal(map[string]any{
		"scan_id":     scan.ID,
		"targets":     len(targets),
		"credentials": len(creds),
	}); mErr == nil {
		auth.SetAuditDetail(ctx, detail)
	}

	runner := cfg.Runner
	scanStore := cfg.Store
	go func() {
		// Detached from the request context: the scan must outlive the HTTP
		// request that started it.
		bg := context.Background()
		if err := runner.Run(bg, scan.ID, targets, creds); err != nil {
			logger.Error("scan run failed",
				slog.String("scan_id", scan.ID.String()),
				slog.String("error", err.Error()),
			)
			errMsg := err.Error()
			if _, finishErr := scanStore.FinishScan(bg, store.FinishScanParams{
				ID:     scan.ID,
				Status: "failed",
				Error:  &errMsg,
			}); finishErr != nil {
				logger.Error("recording scan failure failed",
					slog.String("scan_id", scan.ID.String()),
					slog.String("error", finishErr.Error()),
				)
			}
		}
	}()

	return scan, nil
}

// createScanHandler handles POST /api/v1/scans: decodes the JSON request and
// delegates to StartScan, responding as soon as the row exists rather than
// waiting for the scan to finish.
func createScanHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}

		var req createScanRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "decoding request body: "+err.Error())
			return
		}

		creds := make([]Credential, 0, len(req.Credentials))
		for _, c := range req.Credentials {
			creds = append(creds, Credential(c))
		}

		scan, err := StartScan(r.Context(), cfg, req.Targets, creds)
		if err != nil {
			writeError(w, statusForScanErr(err), err.Error())
			return
		}

		writeJSON(w, http.StatusCreated, scan)
	}
}

// statusForScanErr maps StartScan's sentinel errors to HTTP status codes.
func statusForScanErr(err error) int {
	switch {
	case errors.Is(err, ErrNoTargets):
		return http.StatusBadRequest
	case errors.Is(err, ErrRunnerNotWired):
		return http.StatusNotImplemented
	case errors.Is(err, ErrStoreNotWired):
		return http.StatusInternalServerError
	default:
		return http.StatusInternalServerError
	}
}
