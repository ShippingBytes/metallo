package api

import (
	"net/http"
	"strconv"

	"github.com/shippingbytes/metallo/internal/store"
)

// defaultAuditLimit / maxAuditLimit bound GET /api/v1/audit's page size.
const (
	defaultAuditLimit = 100
	maxAuditLimit     = 1000
)

// listAuditHandler handles GET /api/v1/audit: the append-only audit log,
// newest first, capped by ?limit (default 100, max 1000). Admin-only —
// enforced by the RBAC chokepoint (cmd/metallod registers "/api/v1/audit" in
// Auth.AdminPaths), not by a check here, so the single-chokepoint rule holds.
func listAuditHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}

		limit := defaultAuditLimit
		if v := r.URL.Query().Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				writeError(w, http.StatusBadRequest, "invalid limit: must be a positive integer")
				return
			}
			if n > maxAuditLimit {
				n = maxAuditLimit
			}
			limit = n
		}

		entries, err := cfg.Store.ListAuditEntries(r.Context(), limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "listing audit entries: "+err.Error())
			return
		}
		if entries == nil {
			entries = []store.AuditEntry{}
		}
		writeJSON(w, http.StatusOK, entries)
	}
}
