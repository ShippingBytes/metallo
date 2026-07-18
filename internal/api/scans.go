package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/gianarb/prospect/internal/store"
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

// createScanHandler handles POST /api/v1/scans: validates the request,
// creates the scan row, and — if a ScanRunner is wired — kicks off the scan
// in the background, responding as soon as the row exists rather than
// waiting for the scan to finish.
func createScanHandler(cfg Config) http.HandlerFunc {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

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
		if len(req.Targets) == 0 {
			writeError(w, http.StatusBadRequest, "targets: at least one required")
			return
		}

		if cfg.Runner == nil {
			writeError(w, http.StatusNotImplemented, "scanner not wired")
			return
		}

		scan, err := cfg.Store.CreateScan(r.Context(), req.Targets)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "creating scan: "+err.Error())
			return
		}

		creds := make([]Credential, 0, len(req.Credentials))
		for _, c := range req.Credentials {
			creds = append(creds, Credential{Username: c.Username, Password: c.Password})
		}

		runner := cfg.Runner
		scanStore := cfg.Store
		go func() {
			// Detached from the request context: the scan must outlive the
			// HTTP request that started it.
			ctx := context.Background()
			if err := runner.Run(ctx, scan.ID, req.Targets, creds); err != nil {
				logger.Error("scan run failed",
					slog.String("scan_id", scan.ID.String()),
					slog.String("error", err.Error()),
				)
				errMsg := err.Error()
				if _, finishErr := scanStore.FinishScan(ctx, store.FinishScanParams{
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

		writeJSON(w, http.StatusCreated, scan)
	}
}
