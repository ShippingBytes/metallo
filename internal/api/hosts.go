package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/gianarb/prospect/internal/store"
)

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
