package ui

import (
	"bytes"
	"html/template"
	"log/slog"

	"github.com/yuin/goldmark"

	"github.com/shippingbytes/metallo/docs"
)

// goldmark is the markdown renderer for the UI's collapsible help panels.
//
// Dependency justification (docs/04-build-vs-reuse.md §2 license policy):
// goldmark (github.com/yuin/goldmark) is MIT-licensed — on the permissive
// allowlist — CommonMark-conformant, and with default options it does NOT
// pass raw HTML through (raw HTML blocks/inline are omitted, replaced with
// an HTML comment; angle brackets and quotes inside fenced/inline code are
// HTML-escaped, so fenced code renders as <pre><code> with safe text). The
// content it renders here is author-controlled reference prose: the four
// docs/reference/*.md files embedded from the repo (see docs/embed.go),
// not operator- or user-supplied input. Returning the output as
// template.HTML is therefore safe — there is no untrusted input path into
// the renderer, and a stray "<" in a doc is omitted/escaped rather than
// rendered as a live tag.

// renderRef reads one docs/reference file and renders it to HTML with
// goldmark (default options). On error it logs and returns the empty
// string so a bad embed never breaks the UI — but the files are static and
// trusted, so failures are effectively a build-time invariant.
func renderRef(name string) template.HTML {
	b, err := docs.ReferenceDocs.ReadFile("reference/" + name)
	if err != nil {
		slog.Error("ui: reading embedded reference doc", "name", name, "error", err.Error())
		return ""
	}
	var buf bytes.Buffer
	if err := goldmark.New().Convert(b, &buf); err != nil {
		slog.Error("ui: rendering reference doc", "name", name, "error", err.Error())
		return ""
	}
	return template.HTML(buf.String())
}

// The four help-panel bodies, rendered once at package init from the
// canonical docs/reference/*.md files. They are template.HTML so the
// templates inject them without re-escaping (safe because the content is
// author-controlled — see the goldmark justification above).
var (
	celHelpCache       = renderRef("cel-selectors.md")
	seedHelpCache      = renderRef("seed-templates.md")
	lifecycleHelpCache = renderRef("lifecycle-states.md")
	flowHelpCache      = renderRef("fleet-flow.md")
)

// celHelp returns the rendered CEL selector reference as template.HTML,
// for the Rules page help panel.
func celHelp() template.HTML { return celHelpCache }

// seedHelp returns the rendered seed-template reference as template.HTML,
// for the Profiles page help panel.
func seedHelp() template.HTML { return seedHelpCache }

// lifecycleHelp returns the rendered lifecycle/states reference as
// template.HTML, for the host detail page help panel.
func lifecycleHelp() template.HTML { return lifecycleHelpCache }

// flowHelp returns the rendered fleet-flow overview as template.HTML, for
// the hosts table page help panel.
func flowHelp() template.HTML { return flowHelpCache }
