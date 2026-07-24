package ui

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/api"
	"github.com/shippingbytes/metallo/internal/auth"
	"github.com/shippingbytes/metallo/internal/store"
)

//go:embed templates/*.tmpl assets/htmx.min.js
var embedFS embed.FS

// funcMap holds the small set of presentation helpers the templates use.
var funcMap = template.FuncMap{
	"shortID":       shortID,
	"deref":         deref,
	"reltime":       reltime,
	"strOrDash":     strOrDash,
	"intOrDash":     intOrDash,
	"gibOrDash":     gibOrDash,
	"timeOrDash":    timeOrDash,
	"celHelp":       celHelp,
	"seedHelp":      seedHelp,
	"lifecycleHelp": lifecycleHelp,
	"flowHelp":      flowHelp,
	"makeRows":      makeHostRows,
}

// templates is parsed once at package init: base layout + hosts page +
// partials in a single set, executed by defined name (see
// docs/notes/htmx-go-patterns.md item 3).
var templates = template.Must(
	template.New("metallo").Funcs(funcMap).ParseFS(embedFS, "templates/*.tmpl"),
)

// Handler builds the server-rendered htmx operator UI as an http.Handler,
// reading hosts/scans through cfg.Store and starting scans through the same
// api.StartScan code path the JSON API uses (docs/notes/htmx-go-patterns.md
// item 4: htmx talks to the same logic as the API, no duplicated route
// bodies). cmd/metallod passes the returned handler back into
// api.Config.UI, which mounts it at "/".
func Handler(cfg api.Config) http.Handler {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	h := &handlers{cfg: cfg, logger: logger}

	r := chi.NewRouter()
	r.Get("/", h.index)
	r.Get("/hosts/{id}", h.hostDetail)
	r.Get("/partials/hosts", h.hostsTable)
	r.Get("/partials/hosts/{id}/actions", h.hostActionsPartial)
	r.Get("/partials/scans/{id}", h.scanStatus)
	r.Post("/ui/scans", h.startScan)
	r.Post("/ui/hosts/{id}/actions", h.createHostAction)
	r.Delete("/ui/hosts/{id}", h.deleteHost)

	// Phase 3: profiles + placement rules pages (list/create) and the
	// fleet dry-run panel; actions render on the host detail page.
	r.Get("/profiles", h.profilesPage)
	r.Post("/ui/profiles", h.createProfile)
	r.Get("/ui/profiles/{id}/edit", h.editProfileForm)
	r.Post("/ui/profiles/{id}", h.updateProfile)
	r.Delete("/ui/profiles/{id}", h.deleteProfile)
	r.Get("/rules", h.rulesPage)
	r.Post("/ui/rules", h.createRule)
	r.Post("/ui/rules/dry-run", h.rulesDryRun)

	staticFS, err := fs.Sub(embedFS, "assets")
	if err != nil {
		// Only fails if the embed path is wrong — a build-time invariant.
		panic(fmt.Sprintf("ui: sub filesystem for assets: %v", err))
	}
	r.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))

	return r
}

type handlers struct {
	cfg    api.Config
	logger *slog.Logger
}

// pageData is the model for the hosts page (full render).
type pageData struct {
	Hosts           []store.Host
	Scan            *store.Scan
	DefaultTarget   string
	DefaultUsername string
	ActiveNav       string
	StateFilter     string
	QFilter         string
	IsAdmin         bool
	ActiveActions   map[uuid.UUID]bool
}

// index renders the hosts page. Per docs/notes/htmx-go-patterns.md item 2,
// a single decision point (the HX-Request header) picks the full layout vs
// the content fragment; handler logic is otherwise identical.
func (h *handlers) index(w http.ResponseWriter, r *http.Request) {
	hosts, err := h.cfg.Store.ListHosts(r.Context())
	if err != nil {
		h.fail(w, "listing hosts", err)
		return
	}
	state := r.URL.Query().Get("state")
	q := r.URL.Query().Get("q")
	active, _ := h.cfg.Store.ActiveActionHostIDs(r.Context())
	data := pageData{
		Hosts:         filterHosts(hosts, state, q),
		Scan:          h.latestScan(r),
		DefaultTarget: "127.0.0.1:8000",
		ActiveNav:     "hosts",
		StateFilter:   state,
		QFilter:       q,
		IsAdmin:       isAdmin(r),
		ActiveActions: active,
	}

	name := "base"
	if isHTMX(r) {
		name = "content"
	}
	h.render(w, name, data)
}

// hostsTable renders just the hosts table partial (the htmx poll target).
func (h *handlers) hostsTable(w http.ResponseWriter, r *http.Request) {
	hosts, err := h.cfg.Store.ListHosts(r.Context())
	if err != nil {
		h.fail(w, "listing hosts", err)
		return
	}
	state := r.URL.Query().Get("state")
	q := r.URL.Query().Get("q")
	active, _ := h.cfg.Store.ActiveActionHostIDs(r.Context())
	h.render(w, "hosts_table", makeHostRows(filterHosts(hosts, state, q), isAdmin(r), active))
}

// hostActionsData is the model for the Actions section partial
// (templates/host_actions.tmpl): the host's action history plus the controls
// that trigger a re-inspect from the UI. It is embedded in hostDetailData so
// the full page render and the standalone partial render share one template;
// Polling is true while any action is non-terminal, which keeps the htmx
// self-poll (hx-trigger="every 2s") alive until everything settles — the same
// pattern as scan_status.tmpl.
type hostActionsData struct {
	HostID      uuid.UUID
	Actions     []store.Action
	IsAdmin     bool
	Polling     bool
	ActionError string
}

// hostRowData is the model for one hosts-table row (templates/host_row.tmpl),
// shared by the table render and the per-row poll target so the row markup
// cannot drift between the two. Polling is true while the host has an
// in-flight action, driving the row's self-poll.
type hostRowData struct {
	Host    store.Host
	IsAdmin bool
	Polling bool
}

// makeHostRows wraps a host list for the hosts_table template, stamping the
// caller's admin role onto every row so the per-row Re-inspect control can be
// hidden for viewers, and marking rows whose host has an in-flight action
// (active[host.ID]) so they render a "running" indicator instead of the
// trigger button. The hosts table already self-polls every 3s
// (templates/hosts.tmpl), so in-flight state stays live without any per-row
// polling that the table poll would clobber.
func makeHostRows(hosts []store.Host, isAdmin bool, active map[uuid.UUID]bool) []hostRowData {
	rows := make([]hostRowData, len(hosts))
	for i, h := range hosts {
		rows[i] = hostRowData{Host: h, IsAdmin: isAdmin, Polling: active[h.ID]}
	}
	return rows
}

// hostDetailData is the model for the host detail page: summary facts (on
// Host) plus the full snapshot history and a pretty-printed rendering of the
// latest manifest for the raw section, the host's action history with step
// logs, and profile names resolved for the desired/provisioned badges. The
// embedded hostActionsData drives the Actions section partial.
type hostDetailData struct {
	hostActionsData
	Host           store.Host
	Snapshots      []store.Snapshot
	LatestManifest string // pretty-printed JSON, "" if never inspected
	// DesiredProfile / ProvisionedProfile are display names ("" when unset).
	DesiredProfile     string
	ProvisionedProfile string
	ActiveNav          string
}

// hostDetail renders GET /hosts/{id}: summary facts, the latest inspection
// manifest, and the full snapshot history for one host.
func (h *handlers) hostDetail(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid host id", http.StatusBadRequest)
		return
	}

	host, err := h.cfg.Store.GetHost(r.Context(), id)
	if err != nil {
		if err == store.ErrNotFound {
			http.Error(w, "host not found", http.StatusNotFound)
			return
		}
		h.fail(w, "getting host", err)
		return
	}

	snapshots, err := h.cfg.Store.ListSnapshotsByHost(r.Context(), id)
	if err != nil {
		h.fail(w, "listing snapshots", err)
		return
	}

	data := hostDetailData{Host: host, Snapshots: snapshots, ActiveNav: "hosts"}
	if len(snapshots) > 0 {
		// ListSnapshotsByHost returns newest-first (store.go), so the first
		// element is the latest manifest.
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, snapshots[0].Manifest, "", "  "); err == nil {
			data.LatestManifest = pretty.String()
		} else {
			data.LatestManifest = string(snapshots[0].Manifest)
		}
	}

	if acts, aerr := h.cfg.Store.ListActionsByHost(r.Context(), id); aerr == nil {
		data.hostActionsData = hostActionsData{
			HostID:  id,
			Actions: acts,
			IsAdmin: isAdmin(r),
			Polling: anyActionActive(acts),
		}
	} else {
		h.logger.Warn("listing host actions", slog.String("error", aerr.Error()))
		data.hostActionsData = hostActionsData{HostID: id, IsAdmin: isAdmin(r)}
	}
	data.DesiredProfile = h.profileName(r, host.DesiredProfileID)
	data.ProvisionedProfile = h.profileName(r, host.ProvisionedProfileID)

	name := "host_page"
	if isHTMX(r) {
		name = "host_detail_content"
	}
	h.render(w, name, data)
}

// hostActionsPartial renders GET /partials/hosts/{id}/actions — the Actions
// section of the host detail page, and the htmx self-poll target while any
// action for the host is non-terminal (see hostActionsData.Polling).
func (h *handlers) hostActionsPartial(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid host id", http.StatusBadRequest)
		return
	}
	acts, aerr := h.cfg.Store.ListActionsByHost(r.Context(), id)
	if aerr != nil {
		h.fail(w, "listing host actions", aerr)
		return
	}
	h.render(w, "host_actions", hostActionsData{
		HostID:  id,
		Actions: acts,
		IsAdmin: isAdmin(r),
		Polling: anyActionActive(acts),
	})
}

// hostRowPartial is intentionally absent: per-row live updates are driven by
// the hosts table's existing 3s poll (templates/hosts.tmpl), which re-renders
// every row via makeHostRows + ActiveActionHostIDs. A per-row self-poll would
// race that table poll (innerHTML swap clobbers it), so the row only needs a
// one-shot swap on click (see createHostAction's view=row branch).

// createHostAction handles POST /ui/hosts/{id}/actions — the UI trigger that
// enqueues an action for the server-side engine. It mirrors the JSON API's
// createHostActionHandler (internal/api/actions.go): one action at a time per
// host, type allowlist. Today only "inspect" is exposed from the UI
// (provision/reprovision stay API-only until their UX lands). The response is
// a partial swapped in place: the Actions section for the host detail page
// (default), or a single hosts-table row when ?view=row (the per-row
// Re-inspect button). Admin-only is enforced by the RBAC chokepoint on POST;
// isAdmin() only drives button visibility.
func (h *handlers) createHostAction(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid host id", http.StatusBadRequest)
		return
	}
	actionType := strings.TrimSpace(r.PostFormValue("type"))
	if actionType == "" {
		actionType = store.ActionTypeInspect
	}
	if actionType != store.ActionTypeInspect {
		h.renderActionError(w, r, id, "unsupported action type from the UI: "+actionType, http.StatusBadRequest)
		return
	}
	if _, err := h.cfg.Store.GetHost(r.Context(), id); err != nil {
		if err == store.ErrNotFound {
			http.Error(w, "host not found", http.StatusNotFound)
			return
		}
		h.fail(w, "getting host", err)
		return
	}
	active, err := h.cfg.Store.CountActiveActionsByHost(r.Context(), id)
	if err != nil {
		h.fail(w, "checking active actions", err)
		return
	}
	if active > 0 {
		h.renderActionError(w, r, id, "host already has an action queued or running", http.StatusConflict)
		return
	}
	principal := "unknown"
	if p, ok := auth.PrincipalFromContext(r.Context()); ok {
		principal = p.Name()
	}
	if _, err := h.cfg.Store.CreateAction(r.Context(), store.CreateActionParams{
		HostID:    id,
		Type:      actionType,
		CreatedBy: principal,
	}); err != nil {
		h.fail(w, "creating action", err)
		return
	}

	// Re-render with the new queued action at the top and polling on. For the
	// row view, Polling=true flips the row to "inspect running" immediately;
	// the hosts table's 3s poll keeps it live until the action settles.
	if r.URL.Query().Get("view") == "row" {
		h.renderHostRow(w, r, id, true)
		return
	}
	acts, aerr := h.cfg.Store.ListActionsByHost(r.Context(), id)
	if aerr != nil {
		h.fail(w, "listing host actions", aerr)
		return
	}
	h.render(w, "host_actions", hostActionsData{
		HostID:  id,
		Actions: acts,
		IsAdmin: isAdmin(r),
		Polling: true,
	})
}

// deleteHost handles DELETE /ui/hosts/{id} — the host detail "Danger zone"
// button. On success it sets HX-Redirect so htmx navigates back to the hosts
// list (the detail page is gone). A host with an in-flight action is refused
// with a 409 + an inline error swapped into the result span; a missing host
// 404s.
func (h *handlers) deleteHost(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid host id", http.StatusBadRequest)
		return
	}
	if err := api.DeleteHost(r.Context(), h.cfg, id); err != nil {
		if errors.Is(err, api.ErrHostBusy) {
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprintf(w, `<span class="error">%s — wait for it to finish first.</span>`, err.Error())
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "host not found", http.StatusNotFound)
			return
		}
		h.fail(w, "deleting host", err)
		return
	}
	h.logger.Info("ui deleted host", slog.String("host_id", id.String()))
	w.Header().Set("HX-Redirect", "/")
	w.WriteHeader(http.StatusOK)
}

// renderHostRow re-renders one hosts-table row with Polling set from the
// host's current active-action count. Shared by createHostAction's success
// path and renderActionError's row path so a row click always lands in a
// consistent state.
func (h *handlers) renderHostRow(w http.ResponseWriter, r *http.Request, id uuid.UUID, polling bool) {
	host, err := h.cfg.Store.GetHost(r.Context(), id)
	row := hostRowData{IsAdmin: isAdmin(r), Polling: polling}
	if err == nil {
		row.Host = host
	}
	h.render(w, "host_row", row)
}

// renderActionError re-renders the action partial with an inline error message
// and the given HTTP status (422/409/400), so an htmx-driven failure surfaces
// in place rather than as a blank page. For the row view a 409 (already an
// active action) is the common case: renderHostRow with Polling=true shows
// "inspect running" — the correct feedback, since the host is in fact busy.
func (h *handlers) renderActionError(w http.ResponseWriter, r *http.Request, id uuid.UUID, msg string, status int) {
	w.WriteHeader(status)
	if r.URL.Query().Get("view") == "row" {
		active, _ := h.cfg.Store.CountActiveActionsByHost(r.Context(), id)
		h.renderHostRow(w, r, id, active > 0)
		return
	}
	acts, _ := h.cfg.Store.ListActionsByHost(r.Context(), id)
	h.render(w, "host_actions", hostActionsData{
		HostID:      id,
		Actions:     acts,
		IsAdmin:     isAdmin(r),
		Polling:     anyActionActive(acts),
		ActionError: msg,
	})
}

// isAdmin reports whether the authenticated principal for r has the admin
// role. The RBAC chokepoint (internal/auth.Middleware) populates the context
// for every UI request; under --auth=disabled it injects an anonymous admin,
// so this is true in the lab too. Viewers see no action-trigger buttons.
func isAdmin(r *http.Request) bool {
	p, ok := auth.PrincipalFromContext(r.Context())
	return ok && p.Role == auth.RoleAdmin
}

// anyActionActive reports whether any action in the slice is still non-terminal
// (queued or running) — the condition that keeps an Actions section / row
// self-polling.
func anyActionActive(acts []store.Action) bool {
	for _, a := range acts {
		if a.Status == store.ActionQueued || a.Status == store.ActionRunning {
			return true
		}
	}
	return false
}

// scanStatus renders the live scan status line for one scan (the htmx poll
// target while a scan is running).
func (h *handlers) scanStatus(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid scan id", http.StatusBadRequest)
		return
	}
	scan, err := h.cfg.Store.GetScan(r.Context(), id)
	if err != nil {
		// A finished/absent scan just stops polling; render "no scan".
		h.render(w, "scan_status", (*store.Scan)(nil))
		return
	}
	h.render(w, "scan_status", &scan)
}

// startScan handles the form POST. It decodes form fields and funnels into
// api.StartScan — the exact code path POST /api/v1/scans uses — then renders
// the created scan's status line back into #scan-status.
func (h *handlers) startScan(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	targets := parseTargets(r.PostFormValue("targets"))

	var creds []api.Credential
	if u := strings.TrimSpace(r.PostFormValue("username")); u != "" || r.PostFormValue("password") != "" {
		creds = append(creds, api.Credential{
			Username: u,
			Password: r.PostFormValue("password"),
		})
	}

	scan, err := api.StartScan(r.Context(), h.cfg, targets, creds)
	if err != nil {
		// Validation failures re-render the status area with a message and a
		// 422 (docs/notes/htmx-go-patterns.md item 5).
		w.WriteHeader(http.StatusUnprocessableEntity)
		h.render(w, "scan_error", err.Error())
		return
	}
	h.logger.Info("ui started scan",
		slog.String("scan_id", scan.ID.String()),
		slog.Int("targets", len(targets)),
	)
	h.render(w, "scan_status", &scan)
}

// latestScan returns the most recently started scan, or nil if none — used
// to seed the status line on a fresh page load.
func (h *handlers) latestScan(r *http.Request) *store.Scan {
	scans, err := h.cfg.Store.ListScans(r.Context())
	if err != nil || len(scans) == 0 {
		return nil
	}
	// store.ListScans returns most-recently-started first.
	s := scans[0]
	return &s
}

func (h *handlers) render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		h.logger.Error("rendering template", slog.String("template", name), slog.String("error", err.Error()))
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func (h *handlers) fail(w http.ResponseWriter, what string, err error) {
	h.logger.Error("ui handler failed", slog.String("op", what), slog.String("error", err.Error()))
	http.Error(w, what+": "+err.Error(), http.StatusInternalServerError)
}

// isHTMX reports whether the request came from htmx (vs a normal browser
// navigation), the single full-vs-partial decision point.
func isHTMX(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}

// parseTargets splits the textarea into individual targets on any run of
// whitespace or commas, dropping blanks.
func parseTargets(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func shortID(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// filterHosts narrows the fleet to one state and a case-insensitive
// substring over endpoint/serial/model/vendor, then sorts failures-first
// (failed, ambiguous, in-flight, then the rest in stable order) so the
// operator sees what needs attention before the calm majority.
func filterHosts(hosts []store.Host, state, q string) []store.Host {
	q = strings.ToLower(strings.TrimSpace(q))
	var out []store.Host
	for _, h := range hosts {
		if state != "" && state != "all" && h.State != state {
			continue
		}
		if q != "" {
			hay := strings.ToLower(h.Endpoint + " " + deref(h.Serial) + " " + deref(h.Model) + " " + deref(h.Vendor))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, h)
	}
	sort.SliceStable(out, func(i, j int) bool { return severity(out[i].State) > severity(out[j].State) })
	return out
}

// severity orders states failures-first: failed/ambiguous highest, calm lowest.
func severity(s string) int {
	switch s {
	case "failed":
		return 5
	case "ambiguous":
		return 4
	case "provisioning":
		return 3
	case "provisioned", "inspected", "discovered":
		return 1
	default:
		return 0
	}
}

// strOrDash renders a nullable string column: an em-dash before the host has
// been inspected (nil or empty), the value otherwise.
func strOrDash(s *string) string {
	if s == nil || *s == "" {
		return "—"
	}
	return *s
}

// intOrDash renders a nullable int column (cores/disks/nics/gpus): an
// em-dash before the host has been inspected.
func intOrDash(i *int) string {
	if i == nil {
		return "—"
	}
	return strconv.Itoa(*i)
}

// gibOrDash renders a nullable byte count as human GiB, one decimal place.
func gibOrDash(b *int64) string {
	if b == nil {
		return "—"
	}
	return fmt.Sprintf("%.1f GiB", float64(*b)/(1<<30))
}

// timeOrDash renders a nullable timestamp (inspected_at) with the same
// relative-time formatting as reltime.
func timeOrDash(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return reltime(*t)
}

// reltime renders a compact "time ago" for last-seen columns.
func reltime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	d := time.Since(t)
	switch {
	case d < 2*time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return t.Format("2006-01-02 15:04")
	}
}
