package ui

import (
	"bytes"
	"embed"
	"encoding/json"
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

	"github.com/gianarb/prospect/internal/api"
	"github.com/gianarb/prospect/internal/store"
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
}

// templates is parsed once at package init: base layout + hosts page +
// partials in a single set, executed by defined name (see
// docs/notes/htmx-go-patterns.md item 3).
var templates = template.Must(
	template.New("prospect").Funcs(funcMap).ParseFS(embedFS, "templates/*.tmpl"),
)

// Handler builds the server-rendered htmx operator UI as an http.Handler,
// reading hosts/scans through cfg.Store and starting scans through the same
// api.StartScan code path the JSON API uses (docs/notes/htmx-go-patterns.md
// item 4: htmx talks to the same logic as the API, no duplicated route
// bodies). cmd/prospectd passes the returned handler back into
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
	r.Get("/partials/scans/{id}", h.scanStatus)
	r.Post("/ui/scans", h.startScan)

	// Phase 3: profiles + placement rules pages (list/create) and the
	// fleet dry-run panel; actions render on the host detail page.
	r.Get("/profiles", h.profilesPage)
	r.Post("/ui/profiles", h.createProfile)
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
	data := pageData{
		Hosts:         filterHosts(hosts, state, q),
		Scan:          h.latestScan(r),
		DefaultTarget: "127.0.0.1:8000",
		ActiveNav:     "hosts",
		StateFilter:   state,
		QFilter:       q,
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
	h.render(w, "hosts_table", filterHosts(hosts, state, q))
}

// hostDetailData is the model for the host detail page: summary facts (on
// Host) plus the full snapshot history and a pretty-printed rendering of the
// latest manifest for the raw section, the host's action history with step
// logs, and profile names resolved for the desired/provisioned badges.
type hostDetailData struct {
	Host           store.Host
	Snapshots      []store.Snapshot
	LatestManifest string // pretty-printed JSON, "" if never inspected
	Actions        []store.Action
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
		data.Actions = acts
	} else {
		h.logger.Warn("listing host actions", slog.String("error", aerr.Error()))
	}
	data.DesiredProfile = h.profileName(r, host.DesiredProfileID)
	data.ProvisionedProfile = h.profileName(r, host.ProvisionedProfileID)

	name := "host_page"
	if isHTMX(r) {
		name = "host_detail_content"
	}
	h.render(w, name, data)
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
