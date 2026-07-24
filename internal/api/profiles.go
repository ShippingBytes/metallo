package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/actions"
	"github.com/shippingbytes/metallo/internal/auth"
	"github.com/shippingbytes/metallo/internal/store"
)

// profileRequest is the body of POST/PUT /api/v1/profiles[/{id}].
type profileRequest struct {
	Name         string `json:"name"`
	ImageURL     string `json:"image_url"`
	ImageSHA256  string `json:"image_sha256"`
	SeedUserData string `json:"seed_user_data"`
	Description  string `json:"description"`
}

// ErrInvalidProfile wraps profile validation failures (400s).
var ErrInvalidProfile = errors.New("invalid profile")

// validateProfile is the single write-path validation for profiles, shared
// by the JSON API and the htmx UI form.
func validateProfile(p store.ProfileParams) error {
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidProfile)
	}
	if strings.TrimSpace(p.ImageURL) == "" {
		return fmt.Errorf("%w: image_url is required", ErrInvalidProfile)
	}
	if len(p.ImageSHA256) != 64 || strings.Trim(strings.ToLower(p.ImageSHA256), "0123456789abcdef") != "" {
		return fmt.Errorf("%w: image_sha256 must be 64 hex chars (sha256 of the uncompressed image)", ErrInvalidProfile)
	}
	if err := actions.ValidateSeedTemplate(p.SeedUserData); err != nil {
		return fmt.Errorf("%w: seed_user_data template: %v", ErrInvalidProfile, err)
	}
	return nil
}

// CreateProfile validates and stores a host profile — the shared code path
// for POST /api/v1/profiles and the UI's profile form (the StartScan
// pattern).
func CreateProfile(ctx context.Context, cfg Config, p store.ProfileParams) (store.Profile, error) {
	if cfg.Store == nil {
		return store.Profile{}, ErrStoreNotWired
	}
	p.ImageSHA256 = strings.ToLower(strings.TrimSpace(p.ImageSHA256))
	if err := validateProfile(p); err != nil {
		return store.Profile{}, err
	}
	prof, err := cfg.Store.CreateProfile(ctx, p)
	if err != nil {
		return store.Profile{}, err
	}
	// Audit: identity + name only — never seed_user_data, which may carry
	// operator secrets (docs/02-architecture.md §6).
	if detail, mErr := json.Marshal(map[string]any{"profile_id": prof.ID, "name": prof.Name}); mErr == nil {
		auth.SetAuditDetail(ctx, detail)
	}
	return prof, nil
}

// UpdateProfile validates and replaces every mutable field of a profile — the
// shared code path for PUT /api/v1/profiles/{id} and the UI's edit form.
func UpdateProfile(ctx context.Context, cfg Config, id uuid.UUID, p store.ProfileParams) (store.Profile, error) {
	if cfg.Store == nil {
		return store.Profile{}, ErrStoreNotWired
	}
	p.ImageSHA256 = strings.ToLower(strings.TrimSpace(p.ImageSHA256))
	if err := validateProfile(p); err != nil {
		return store.Profile{}, err
	}
	prof, err := cfg.Store.UpdateProfile(ctx, id, p)
	if err != nil {
		return store.Profile{}, err
	}
	if detail, mErr := json.Marshal(map[string]any{"profile_id": prof.ID, "name": prof.Name}); mErr == nil {
		auth.SetAuditDetail(ctx, detail)
	}
	return prof, nil
}

// DeleteProfile removes a profile — the shared code path for
// DELETE /api/v1/profiles/{id} and the UI's delete button. The schema cascades
// the delete: rules referencing the profile are removed (host_rules.profile_id
// ON DELETE CASCADE) and hosts assigned to it are unassigned
// (hosts.desired/provisioned_profile_id ON DELETE SET NULL).
func DeleteProfile(ctx context.Context, cfg Config, id uuid.UUID) error {
	if cfg.Store == nil {
		return ErrStoreNotWired
	}
	if err := cfg.Store.DeleteProfile(ctx, id); err != nil {
		return err
	}
	if detail, mErr := json.Marshal(map[string]any{"profile_id": id}); mErr == nil {
		auth.SetAuditDetail(ctx, detail)
	}
	return nil
}

func listProfilesHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}
		profiles, err := cfg.Store.ListProfiles(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "listing profiles: "+err.Error())
			return
		}
		if profiles == nil {
			profiles = []store.Profile{}
		}
		writeJSON(w, http.StatusOK, profiles)
	}
}

func createProfileHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req profileRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "decoding request body: "+err.Error())
			return
		}
		prof, err := CreateProfile(r.Context(), cfg, store.ProfileParams(req))
		if err != nil {
			writeError(w, statusForWriteErr(err), err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, prof)
	}
}

func getProfileHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		prof, err := cfg.Store.GetProfile(r.Context(), id)
		if err != nil {
			writeStoreError(w, err, "profile")
			return
		}
		writeJSON(w, http.StatusOK, prof)
	}
}

func updateProfileHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		var req profileRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "decoding request body: "+err.Error())
			return
		}
		prof, err := UpdateProfile(r.Context(), cfg, id, store.ProfileParams(req))
		if err != nil {
			if errors.Is(err, ErrInvalidProfile) {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeStoreError(w, err, "profile")
			return
		}
		writeJSON(w, http.StatusOK, prof)
	}
}

func deleteProfileHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		if err := DeleteProfile(r.Context(), cfg, id); err != nil {
			writeStoreError(w, err, "profile")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// --- shared handler helpers ---

// parseIDParam parses the {id} chi URL parameter, writing a 400 on failure.
func parseIDParam(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id: "+err.Error())
		return uuid.UUID{}, false
	}
	return id, true
}

// writeStoreError maps store errors to HTTP: ErrNotFound -> 404, anything
// else -> 500.
func writeStoreError(w http.ResponseWriter, err error, what string) {
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, what+" not found")
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

// statusForWriteErr maps shared-write-path errors (used by both the JSON
// API and the UI) to HTTP status codes.
func statusForWriteErr(err error) int {
	switch {
	case errors.Is(err, ErrInvalidProfile), errors.Is(err, ErrInvalidRule):
		return http.StatusBadRequest
	case errors.Is(err, ErrStoreNotWired):
		return http.StatusInternalServerError
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}
