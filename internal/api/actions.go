package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/auth"
	"github.com/shippingbytes/metallo/internal/inventory"
	"github.com/shippingbytes/metallo/internal/store"
)

// defaultActionsLimit caps GET /api/v1/actions when ?limit is absent.
const defaultActionsLimit = 100

// listActionsHandler handles GET /api/v1/actions[?limit=N].
func listActionsHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}
		limit := defaultActionsLimit
		if v := r.URL.Query().Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				writeError(w, http.StatusBadRequest, "limit must be a positive integer")
				return
			}
			limit = n
		}
		acts, err := cfg.Store.ListActions(r.Context(), limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "listing actions: "+err.Error())
			return
		}
		if acts == nil {
			acts = []store.Action{}
		}
		writeJSON(w, http.StatusOK, acts)
	}
}

// getActionHandler handles GET /api/v1/actions/{id}.
func getActionHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		a, err := cfg.Store.GetAction(r.Context(), id)
		if err != nil {
			writeStoreError(w, err, "action")
			return
		}
		writeJSON(w, http.StatusOK, a)
	}
}

// listHostActionsHandler handles GET /api/v1/hosts/{id}/actions.
func listHostActionsHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		if _, err := cfg.Store.GetHost(r.Context(), id); err != nil {
			writeStoreError(w, err, "host")
			return
		}
		acts, err := cfg.Store.ListActionsByHost(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "listing actions: "+err.Error())
			return
		}
		if acts == nil {
			acts = []store.Action{}
		}
		writeJSON(w, http.StatusOK, acts)
	}
}

// createHostActionRequest is the body of POST /api/v1/hosts/{id}/actions:
// the explicit operator trigger. "reprovision" is provisioning's
// confirmation word — it enqueues the same provision action type but is
// allowed on hosts already observed "provisioned" (or "failed"), which the
// plain "provision" type refuses (docs/02-architecture.md §2: reprovision
// requires explicit confirmation). An optional profile_id sets the host's
// desired profile in the same request.
type createHostActionRequest struct {
	Type      string `json:"type"`
	ProfileID string `json:"profile_id,omitempty"`
}

// createHostActionHandler handles POST /api/v1/hosts/{id}/actions.
func createHostActionHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		var req createHostActionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "decoding request body: "+err.Error())
			return
		}

		host, err := cfg.Store.GetHost(r.Context(), id)
		if err != nil {
			writeStoreError(w, err, "host")
			return
		}

		// One action at a time per host.
		active, err := cfg.Store.CountActiveActionsByHost(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if active > 0 {
			writeError(w, http.StatusConflict, "host already has an action queued or running")
			return
		}

		// Optional explicit profile assignment rides along.
		if strings.TrimSpace(req.ProfileID) != "" {
			pid, perr := uuid.Parse(req.ProfileID)
			if perr != nil {
				writeError(w, http.StatusBadRequest, "profile_id must be a profile UUID")
				return
			}
			if _, perr := cfg.Store.GetProfile(r.Context(), pid); perr != nil {
				writeStoreError(w, perr, "profile")
				return
			}
			host, err = cfg.Store.SetHostDesiredProfile(r.Context(), id, &pid)
			if err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}

		var actionType string
		switch req.Type {
		case "inspect":
			actionType = store.ActionTypeInspect
		case "provision":
			if host.State == store.HostStateProvisioned {
				writeError(w, http.StatusConflict,
					`host is already provisioned — reprovisioning wipes its disk and requires the explicit "reprovision" action type`)
				return
			}
			if err := requireProvisionable(host); err != nil {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			actionType = store.ActionTypeProvision
		case "reprovision":
			if err := requireProvisionable(host); err != nil {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			actionType = store.ActionTypeProvision
		default:
			writeError(w, http.StatusBadRequest, "type must be one of inspect, provision, reprovision")
			return
		}

		principal := "unknown"
		if p, pok := auth.PrincipalFromContext(r.Context()); pok {
			principal = p.Name()
		}
		a, err := cfg.Store.CreateAction(r.Context(), store.CreateActionParams{
			HostID:    id,
			Type:      actionType,
			CreatedBy: principal,
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "creating action: "+err.Error())
			return
		}
		if detail, mErr := json.Marshal(map[string]any{
			"action_id": a.ID, "host_id": id, "type": req.Type,
		}); mErr == nil {
			auth.SetAuditDetail(r.Context(), detail)
		}
		writeJSON(w, http.StatusCreated, a)
	}
}

// requireProvisionable checks the host-side preconditions shared by
// provision and reprovision triggers: inspected at least once, and a
// desired profile to provision.
func requireProvisionable(h store.Host) error {
	if h.InspectedAt == nil {
		return errors.New("host has never been inspected — provisioning requires facts (run an inspect action first)")
	}
	if h.DesiredProfileID == nil {
		return errors.New("host has no desired profile — set one via a placement rule or the profile_id field")
	}
	return nil
}

// patchHostRequest is the body of PATCH /api/v1/hosts/{id}. Pointer fields:
// only what is present is changed.
type patchHostRequest struct {
	Pinned *bool `json:"pinned,omitempty"`
}

// patchHostHandler handles PATCH /api/v1/hosts/{id} — today just the
// rule-evaluation pin (docs/02-architecture.md §2: pins beat rules).
func patchHostHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		var req patchHostRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "decoding request body: "+err.Error())
			return
		}
		if req.Pinned == nil {
			writeError(w, http.StatusBadRequest, "nothing to patch (supported: pinned)")
			return
		}
		host, err := cfg.Store.SetHostPinned(r.Context(), id, *req.Pinned)
		if err != nil {
			writeStoreError(w, err, "host")
			return
		}
		if detail, mErr := json.Marshal(map[string]any{"host_id": id, "pinned": *req.Pinned}); mErr == nil {
			auth.SetAuditDetail(r.Context(), detail)
		}
		writeJSON(w, http.StatusOK, host)
	}
}

// patchHostLabelsRequest is the body of PATCH /api/v1/hosts/{id}/labels: a
// merge patch over the user's labels. A null value deletes the key.
type patchHostLabelsRequest struct {
	Labels map[string]*string `json:"labels"`
}

// PatchHostLabels applies a user-label merge patch — the shared code path
// for the JSON API (and any future UI form). Reserved auto-derived keys
// (vendor, arch, model) are system-owned and rejected: they are recomputed
// from facts on every inspection, so a user write would silently vanish
// (docs/02-architecture.md §2's auto-derived labels; the reserved-namespace
// rule is documented on inventory.AutoLabelKeys).
func PatchHostLabels(ctx context.Context, cfg Config, id uuid.UUID, patch map[string]*string) (store.Host, error) {
	if cfg.Store == nil {
		return store.Host{}, ErrStoreNotWired
	}
	if len(patch) == 0 {
		return store.Host{}, fmt.Errorf("%w: labels object is required", ErrInvalidLabels)
	}
	for k := range patch {
		if strings.TrimSpace(k) == "" {
			return store.Host{}, fmt.Errorf("%w: empty label key", ErrInvalidLabels)
		}
		if inventory.IsAutoLabelKey(k) {
			return store.Host{}, fmt.Errorf("%w: %q is a system-owned auto-derived key (reserved: %s)",
				ErrInvalidLabels, k, strings.Join(inventory.AutoLabelKeys, ", "))
		}
	}
	host, err := cfg.Store.GetHost(ctx, id)
	if err != nil {
		return store.Host{}, err
	}
	merged := make(map[string]string, len(host.Labels)+len(patch))
	for k, v := range host.Labels {
		merged[k] = v
	}
	for k, v := range patch {
		if v == nil {
			delete(merged, k)
			continue
		}
		merged[k] = *v
	}
	updated, err := cfg.Store.UpdateHostLabels(ctx, id, merged)
	if err != nil {
		return store.Host{}, err
	}
	if detail, mErr := json.Marshal(map[string]any{"host_id": id, "labels_changed": len(patch)}); mErr == nil {
		auth.SetAuditDetail(ctx, detail)
	}
	return updated, nil
}

// ErrInvalidLabels wraps label-patch validation failures (400s).
var ErrInvalidLabels = errors.New("invalid labels")

// patchHostLabelsHandler handles PATCH /api/v1/hosts/{id}/labels.
func patchHostLabelsHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		var req patchHostLabelsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "decoding request body: "+err.Error())
			return
		}
		host, err := PatchHostLabels(r.Context(), cfg, id, req.Labels)
		if err != nil {
			switch {
			case errors.Is(err, ErrInvalidLabels):
				writeError(w, http.StatusBadRequest, err.Error())
			case errors.Is(err, store.ErrNotFound):
				writeError(w, http.StatusNotFound, "host not found")
			default:
				writeError(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, host)
	}
}
