package ui

// Phase 3 UI: profiles + placement rules pages (list/create forms) and the
// fleet dry-run panel. Same pattern as the scan form — every mutation
// funnels through the shared api.* code paths so the htmx UI and the JSON
// API cannot drift (docs/notes/htmx-go-patterns.md item 4).

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/actions"
	"github.com/shippingbytes/metallo/internal/api"
	"github.com/shippingbytes/metallo/internal/store"
)

// profilesPageData is the model for the profiles page.
type profilesPageData struct {
	Profiles  []store.Profile
	Error     string
	IsAdmin   bool
	ActiveNav string
}

// profileEditRowData is the model for the per-row edit form (templates/
// profile_edit_row.tmpl), rendered when an Edit button swaps a profile row
// into its edit form.
type profileEditRowData struct {
	Profile store.Profile
	Error   string
}

// profilesPage renders GET /profiles.
func (h *handlers) profilesPage(w http.ResponseWriter, r *http.Request) {
	h.renderProfilesPage(w, r, "")
}

func (h *handlers) renderProfilesPage(w http.ResponseWriter, r *http.Request, formErr string) {
	profiles, err := h.cfg.Store.ListProfiles(r.Context())
	if err != nil {
		h.fail(w, "listing profiles", err)
		return
	}
	data := profilesPageData{Profiles: profiles, Error: formErr, IsAdmin: isAdmin(r), ActiveNav: "profiles"}
	name := "profiles_page"
	if isHTMX(r) {
		name = "profiles_content"
	}
	h.render(w, name, data)
}

// editProfileForm renders GET /ui/profiles/{id}/edit — a profile row swapped
// into its pre-filled edit form. The form POSTs to /ui/profiles/{id} and
// refreshes the profiles list; Cancel re-fetches the list.
func (h *handlers) editProfileForm(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid profile id", http.StatusBadRequest)
		return
	}
	prof, err := h.cfg.Store.GetProfile(r.Context(), id)
	if err != nil {
		if err == store.ErrNotFound {
			http.Error(w, "profile not found", http.StatusNotFound)
			return
		}
		h.fail(w, "getting profile", err)
		return
	}
	h.render(w, "profile_edit_row", profileEditRowData{Profile: prof})
}

// updateProfile handles POST /ui/profiles/{id} — the edit form submission.
// On success it re-renders the profiles list; a validation failure re-renders
// the edit form in place with the error.
func (h *handlers) updateProfile(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid profile id", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	p := store.ProfileParams{
		Name:         strings.TrimSpace(r.PostFormValue("name")),
		ImageURL:     strings.TrimSpace(r.PostFormValue("image_url")),
		ImageSHA256:  strings.TrimSpace(r.PostFormValue("image_sha256")),
		SeedUserData: r.PostFormValue("seed_user_data"),
		Description:  strings.TrimSpace(r.PostFormValue("description")),
	}
	prof, err := api.UpdateProfile(r.Context(), h.cfg, id, p)
	if err != nil {
		// Re-render the edit form with the error so the operator keeps their
		// in-progress edits; a 422 signals a validation issue to htmx.
		w.WriteHeader(http.StatusUnprocessableEntity)
		prof, _ := h.cfg.Store.GetProfile(r.Context(), id)
		h.render(w, "profile_edit_row", profileEditRowData{Profile: prof, Error: err.Error()})
		return
	}
	h.logger.Info("ui updated profile", slog.String("profile_id", prof.ID.String()), slog.String("name", prof.Name))
	h.renderProfilesPage(w, r, "")
}

// deleteProfile handles DELETE /ui/profiles/{id} — the per-row delete button.
// The schema cascades (rules removed, hosts unassigned); on success it
// re-renders the profiles list.
func (h *handlers) deleteProfile(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid profile id", http.StatusBadRequest)
		return
	}
	if err := api.DeleteProfile(r.Context(), h.cfg, id); err != nil {
		if err == store.ErrNotFound {
			http.Error(w, "profile not found", http.StatusNotFound)
			return
		}
		h.fail(w, "deleting profile", err)
		return
	}
	h.logger.Info("ui deleted profile", slog.String("profile_id", id.String()))
	h.renderProfilesPage(w, r, "")
}

// createProfile handles the profiles form POST (htmx). On success it
// re-renders the page content; validation failures re-render with the
// error and a 422.
func (h *handlers) createProfile(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	p := store.ProfileParams{
		Name:         strings.TrimSpace(r.PostFormValue("name")),
		ImageURL:     strings.TrimSpace(r.PostFormValue("image_url")),
		ImageSHA256:  strings.TrimSpace(r.PostFormValue("image_sha256")),
		SeedUserData: r.PostFormValue("seed_user_data"),
		Description:  strings.TrimSpace(r.PostFormValue("description")),
	}
	prof, err := api.CreateProfile(r.Context(), h.cfg, p)
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		h.renderProfilesPage(w, r, err.Error())
		return
	}
	h.logger.Info("ui created profile", slog.String("profile_id", prof.ID.String()), slog.String("name", prof.Name))
	h.renderProfilesPage(w, r, "")
}

// rulesPageData is the model for the rules page. ProfileNames resolves
// rule.ProfileID -> name for the table.
type rulesPageData struct {
	Rules        []store.Rule
	Profiles     []store.Profile
	ProfileNames map[uuid.UUID]string
	Error        string
	DryRun       *actions.DryRunResult
	DryRunError  string
	ActiveNav    string
}

// rulesPage renders GET /rules.
func (h *handlers) rulesPage(w http.ResponseWriter, r *http.Request) {
	h.renderRulesPage(w, r, rulesPageData{})
}

func (h *handlers) renderRulesPage(w http.ResponseWriter, r *http.Request, data rulesPageData) {
	data.ActiveNav = "rules"
	rules, err := h.cfg.Store.ListRules(r.Context())
	if err != nil {
		h.fail(w, "listing rules", err)
		return
	}
	profiles, err := h.cfg.Store.ListProfiles(r.Context())
	if err != nil {
		h.fail(w, "listing profiles", err)
		return
	}
	data.Rules = rules
	data.Profiles = profiles
	data.ProfileNames = make(map[uuid.UUID]string, len(profiles))
	for _, p := range profiles {
		data.ProfileNames[p.ID] = p.Name
	}
	name := "rules_page"
	if isHTMX(r) {
		name = "rules_content"
	}
	h.render(w, name, data)
}

// createRule handles the rules form POST (htmx): selector compile-validated
// through the same api.CreateRule path as the JSON API.
func (h *handlers) createRule(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	priority, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("priority")))
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		h.renderRulesPage(w, r, rulesPageData{Error: "priority must be an integer"})
		return
	}
	profileID, err := uuid.Parse(strings.TrimSpace(r.PostFormValue("profile_id")))
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		h.renderRulesPage(w, r, rulesPageData{Error: "pick a target profile"})
		return
	}
	rule, err := api.CreateRule(r.Context(), h.cfg, store.RuleParams{
		Name:      strings.TrimSpace(r.PostFormValue("name")),
		Priority:  priority,
		Selector:  strings.TrimSpace(r.PostFormValue("selector")),
		ProfileID: profileID,
	})
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		h.renderRulesPage(w, r, rulesPageData{Error: err.Error()})
		return
	}
	h.logger.Info("ui created rule", slog.String("rule_id", rule.ID.String()), slog.String("name", rule.Name))
	h.renderRulesPage(w, r, rulesPageData{})
}

// rulesDryRun handles the dry-run button: evaluates the stored rules over
// the fleet (api.RunRulesDryRun — the same path as POST
// /api/v1/rules/dry-run) and re-renders the page with the diff panel.
func (h *handlers) rulesDryRun(w http.ResponseWriter, r *http.Request) {
	res, err := api.RunRulesDryRun(r.Context(), h.cfg)
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		h.renderRulesPage(w, r, rulesPageData{DryRunError: err.Error()})
		return
	}
	h.renderRulesPage(w, r, rulesPageData{DryRun: &res})
}

// profileName resolves a profile id to its display name; "" for nil, the
// short id when the profile has been deleted.
func (h *handlers) profileName(r *http.Request, id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	p, err := h.cfg.Store.GetProfile(r.Context(), *id)
	if err != nil {
		return shortID(id.String())
	}
	return p.Name
}
