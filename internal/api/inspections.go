package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/auth"
	"github.com/shippingbytes/metallo/internal/inventory"
	"github.com/shippingbytes/metallo/internal/store"
)

// inspectionAcceptedResponse is the body of a successful
// POST /api/v1/inspections, exactly per docs/notes/inspection-contract.md:
// `202 {"snapshot_id": "..."}`.
type inspectionAcceptedResponse struct {
	SnapshotID uuid.UUID `json:"snapshot_id"`
}

// createInspectionHandler handles POST /api/v1/inspections, the fixed
// contract in docs/notes/inspection-contract.md (BINDING) between the
// ramdisk agent and the server:
//
//	202 {"snapshot_id": "..."}       — matched a known host, snapshot stored
//	404 {"error": "unknown system_uuid"} — no host matches system_uuid
//	400                                — malformed body / wrong schema_version
//
// Decoding and schema-version validation happen here (protocol-shaped, like
// StartScan's ErrNoTargets check); matching, storage, and denormalization
// are internal/inventory.RecordInspection's job.
func createInspectionHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}

		var m inventory.Manifest
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			writeError(w, http.StatusBadRequest, "decoding request body: "+err.Error())
			return
		}
		if m.SchemaVersion != inventory.SupportedSchemaVersion {
			writeError(w, http.StatusBadRequest, "unsupported schema_version")
			return
		}
		if m.SystemUUID == "" {
			writeError(w, http.StatusBadRequest, "malformed manifest: system_uuid required")
			return
		}

		// Audit summary: system uuid + fact counts, never raw manifest bytes.
		if detail, mErr := json.Marshal(map[string]any{
			"system_uuid": m.SystemUUID,
			"disks":       len(m.Facts.Disks),
			"nics":        len(m.Facts.NICs),
		}); mErr == nil {
			auth.SetAuditDetail(r.Context(), detail)
		}

		inv := inventory.New(cfg.Store)
		snap, err := inv.RecordInspection(r.Context(), m)
		if err != nil {
			if errors.Is(err, inventory.ErrUnknownSystem) {
				writeError(w, http.StatusNotFound, "unknown system_uuid")
				return
			}
			writeError(w, http.StatusInternalServerError, "recording inspection: "+err.Error())
			return
		}

		// One accepted manifest == one stored snapshot (docs/02 §7).
		if cfg.Metrics != nil {
			cfg.Metrics.InspectionsReceived.Add(r.Context(), 1)
		}

		writeJSON(w, http.StatusAccepted, inspectionAcceptedResponse{SnapshotID: snap.ID})
	}
}

// listHostSnapshotsHandler handles GET /api/v1/hosts/{id}/snapshots: every
// hardware_snapshots row for a host, newest first, manifest included.
func listHostSnapshotsHandler(cfg Config) http.HandlerFunc {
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

		if _, err := cfg.Store.GetHost(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "host not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "getting host: "+err.Error())
			return
		}

		snapshots, err := cfg.Store.ListSnapshotsByHost(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "listing snapshots: "+err.Error())
			return
		}
		if snapshots == nil {
			snapshots = []store.Snapshot{}
		}
		writeJSON(w, http.StatusOK, snapshots)
	}
}
