package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/auth"
	"github.com/shippingbytes/metallo/internal/store"
)

// ErrHostBusy is returned by DeleteHost when the host has a queued or running
// action — deleting it mid-inspect/provision would orphan the engine's work.
var ErrHostBusy = errors.New("host has an action queued or running")

// listHostsHandler handles GET /api/v1/hosts.
func listHostsHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}

		hosts, err := cfg.Store.ListHosts(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "listing hosts: "+err.Error())
			return
		}
		if hosts == nil {
			hosts = []store.Host{}
		}
		writeJSON(w, http.StatusOK, hosts)
	}
}

// getHostHandler handles GET /api/v1/hosts/{id}.
func getHostHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}

		id, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid host id: "+err.Error())
			return
		}

		host, err := cfg.Store.GetHost(r.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "host not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "getting host: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, host)
	}
}

// DeleteHost removes a host — the shared code path for
// DELETE /api/v1/hosts/{id} and the UI's delete button. It refuses a host with
// an in-flight action (the engine would be left working on a ghost); the
// schema cascades the row's actions and inspection snapshots
// (ON DELETE CASCADE).
func DeleteHost(ctx context.Context, cfg Config, id uuid.UUID) error {
	if cfg.Store == nil {
		return ErrStoreNotWired
	}
	if _, err := cfg.Store.GetHost(ctx, id); err != nil {
		return err // ErrNotFound surfaces as 404 via writeStoreError
	}
	active, err := cfg.Store.CountActiveActionsByHost(ctx, id)
	if err != nil {
		return err
	}
	if active > 0 {
		return ErrHostBusy
	}
	if err := cfg.Store.DeleteHost(ctx, id); err != nil {
		return err
	}
	if detail, mErr := json.Marshal(map[string]any{"host_id": id}); mErr == nil {
		auth.SetAuditDetail(ctx, detail)
	}
	return nil
}

// deleteHostHandler handles DELETE /api/v1/hosts/{id}.
func deleteHostHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid host id: "+err.Error())
			return
		}
		if err := DeleteHost(r.Context(), cfg, id); err != nil {
			if errors.Is(err, ErrHostBusy) {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeStoreError(w, err, "host")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
