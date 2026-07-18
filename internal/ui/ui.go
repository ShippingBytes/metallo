package ui

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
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
	"shortID": shortID,
	"deref":   deref,
	"reltime": reltime,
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
	r.Get("/partials/hosts", h.hostsTable)
	r.Get("/partials/scans/{id}", h.scanStatus)
	r.Post("/ui/scans", h.startScan)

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
	data := pageData{
		Hosts:         hosts,
		Scan:          h.latestScan(r),
		DefaultTarget: "127.0.0.1:8000",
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
	h.render(w, "hosts_table", hosts)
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
