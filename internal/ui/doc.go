// Package ui implements prospectd's server-rendered operator UI: htmx +
// templ (or stdlib html/template) templates, assets embedded via go:embed,
// reading only the public REST API — no separate frontend build, no
// React/Svelte/npm toolchain in the build.
//
// See docs/02-architecture.md §8 (Technology choices — UI row: "reads
// public API only... keeps the API honest") and docs/04-build-vs-reuse.md
// §1 (UI: server-rendered HTML + htmx, 0BSD; templ or html/template; no
// npm toolchain in the build).
package ui
