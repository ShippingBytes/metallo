// Package docs embeds the canonical reference documentation that lives
// under docs/reference/ so the UI can render it from the single prose
// source of truth (no copied text that can drift). go:embed patterns are
// relative to this file's package directory and cannot use "..", so the
// embed shim lives here next to the .md files rather than in internal/ui.
package docs

import "embed"

// ReferenceDocs is the embedded docs/reference/ tree. The four canonical
// reference pages are cel-selectors.md, seed-templates.md,
// lifecycle-states.md, and fleet-flow.md. Callers read them via
// ReferenceDocs.ReadFile("reference/<name>.md").
//
//go:embed reference/cel-selectors.md reference/seed-templates.md reference/lifecycle-states.md reference/fleet-flow.md
var ReferenceDocs embed.FS
