---
target: internal/ui/templates/ (Prospect ops dashboard)
total_score: 26
p0_count: 1
p1_count: 3
timestamp: 2026-07-21T13-18-25Z
slug: internal-ui-templates
---
# Prospect UI — Design Critique

**Method: dual-agent (A: design review · B: detector + rendered-HTML evidence)**
**Target:** `internal/ui/templates/` (the Prospect ops dashboard). Browser overlay injection skipped — no browser-automation tool exposed + no HMR dev server (go:embed templates served by prospectd). Deterministic evidence = CLI detector on rendered HTML snapshots.

## Design Health Score

| # | Heuristic | Score | Key Issue |
|---|-----------|-------|-----------|
| 1 | Visibility of System Status | 3 | htmx polling (hosts 3s, scan 2s, self-terminating) is good; no submit-button loading state, no progress for long provisions, no skeleton on initial load. |
| 2 | Match System / Real World | 3 | Operator language throughout (Endpoint, Redfish, BMC firmware, CEL); jargon explained via inline help. Appropriate for experts. |
| 3 | User Control and Freedom | 2 | Back-link on host detail; no cancel on a running scan, no undo for profile/rule creation, no filter-clear. |
| 4 | Consistency and Standards | 3 | Pill/section/table/count pattern consistent; nav has no `aria-current`/active state — identical on every page. |
| 5 | Error Prevention | 2 | Dry-run before apply is excellent; no destructive-op confirmation, no `priority` constraint, no "create a profile first" guard on the rules form. |
| 6 | Recognition Rather Than Recall | 3 | Inline help everywhere; pills carry text labels; but `shortID` (8 chars) everywhere and the full ID is never shown — can't copy/paste to a colleague. |
| 7 | Flexibility and Efficiency | 1 | No keyboard shortcuts, no bulk actions, no search/filter on the 200-host table, no deep-link to a filtered view. |
| 8 | Aesthetic and Minimalist Design | 3 | Mostly clean; the Actions Steps column fights the layout; hosts table is 14 cols with no responsive collapse. |
| 9 | Error Recovery | 2 | Errors render inline; but action errors are buried inside a `<details>` summary in a table cell, mistyped as `.form-error`, no recovery suggestion, no auto-expand. |
| 10 | Help and Documentation | 4 | Genuinely excellent: task-focused inline `details.help` on every page, collapses out of the way, goldmark-rendered. |
| **Total** | | **26/40** | **Acceptable — significant improvements before users are happy** |

## Anti-Patterns Verdict

**Does this look AI-generated?** LLM assessment: **not AI slop, but not yet earned familiarity.** No gradient text, glassmorphism, flat-people illustrations, "Get started" hero, or cream/sand background (PRODUCT.md bans it; tokens obey). The OKLCH token system has a real point of view ("machine room at 3am, one amber indicator") — a personality tell, not an AI default. Dark-first with OS-preference light override is correctly done. The tells that would make a Linear/Stripe-fluent user pause: (a) every section is the same `h2` uppercase-muted + table + `.count` "N host(s)" shape across all five pages — templated rhythm tipping toward "generated scaffold"; (b) component vocabulary incomplete (buttons lack active/disabled/loading); (c) lazy "host(s)/action(s)/snapshot(s)" pluralization. Together they read as "an engineer built this with a template and didn't push the last 10%."

**Deterministic scan:** detector on rendered HTML, exit 2, 12 findings (3 rules × 4 pages):
- `single-font` (4) — **false positive.** CSS defines two families (`--font-body` + `--font-mono`); the detector can't resolve the `var(--font-body)` indirection and misfires on the body. Two-font pairing is present and intentional.
- `flat-type-hierarchy` (4) — **false positive per register**, with a real caveat. Compressed hierarchy is intentional for ops density, BUT the scale is 11 distinct sizes between 11.2px and 17.6px with several only ~0.3px apart (11.2 vs 11.5, 12.5 vs 12.8 vs 13.1) — that's closer to drift than a deliberate scale. Worth a consolidate pass.
- `em-dash-overuse` (4) — **partially false positive.** Table null-cell `—` placeholders and the `<title>` brand separator are intentional and shouldn't count. The remaining em-dashes are concentrated in the goldmark-rendered help/docs panels — that subset is a legitimate review target, not the whole-file count.

**Visual overlays:** none — browser overlay injection unavailable (no browser tool + no HMR server).

## Overall Impression

A disciplined, on-brief token foundation and good information architecture, underserved at the highest-stakes moment: a failed provision. The exception is loud in color but quiet in layout — the failed action's error is buried behind a disclosure inside a table cell, exactly where an on-call operator at 3am needs it most. The single biggest opportunity: make the exception loud in *layout* too, starting with the action step log.

## What's Working

1. **The OKLCH token system is disciplined and on-brief.** Dark-first, `prefers-color-scheme: light` flips only the semantic layer; `--primary` ochre held in reserve; only `--warn`/`--danger` loud. "Calm at steady state, loud at the exception" is genuinely achieved at the token layer.
2. **Inline help `details.help` on every page** — lifecycle/CEL/seed/fleet-flow, task-focused, collapses out of the way. The strongest single pattern; earns the 4 on heuristic 10.
3. **htmx polling with self-termination** — `scan_status` emits `hx-trigger="every 2s"` only when `!FinishedAt`; `hosts_table` polls every 3s. Status visible without manual refresh; polling stops itself.

## Priority Issues

### [P0] Steps-as-column in the Actions table
- **What:** `host_detail.tmpl` lines 43-75 — step logs (ordered, timestamped, long, with a separate error) are the 6th column of the Actions table via a `<details>` inside a `<td>`.
- **Why it matters:** This is the surface an operator hits the instant a provision fails — the highest-stakes moment in the product. The `<details>` traps the log in a ~250px cell, the error is buried in the `<summary>` as `3 step(s) · <error>`, and the widget-in-cell breaks table semantics and screen-reader flow. Undermines "show the work, not the marketing."
- **Fix:** Restructure Actions as a list of action blocks, not a table. One-line head (`pill status` + `Type` + `muted: created · by · finished`), then the error **full-width above the steps** in a dedicated `.action-error` class, then the step log as a full-width `<details>` that is `open` when `.Error` is set. Use `<ol>` (ordered). Add `.action`/`.action-head`/`.action-error` styles.
- **Suggested command:** `/impeccable layout`

### [P1] Button states incomplete (violates product register)
- **What:** `button` has default + `:hover` + `:focus-visible` only. No `:active`, no `[disabled]`, no loading. Start scan / Create profile / Create rule / Dry-run give zero feedback between click and poll-return → users double-submit.
- **Why it matters:** Product register requires default/hover/focus/active/disabled/loading/error on every interactive component.
- **Fix:** Add `button:active` press, `button[disabled]` muted + `cursor: not-allowed`, wire `hx-disabled-elt="this"` + an `hx-indicator` `.is-loading`/`aria-busy` style on the four submit buttons.
- **Suggested command:** `/impeccable harden`

### [P1] No nav active state / no `aria-current`
- **What:** `nav.top a` has no active/current styling — Hosts/Profiles/Rules look identical on every page.
- **Why it matters:** Operators lose their place between pages; violates "always show current location" + heuristic 4.
- **Fix:** Pass current page to template; render `aria-current="page"` on the matching link; `nav.top a[aria-current="page"] { opacity:1; text-decoration:underline; }`.
- **Suggested command:** `/impeccable polish`

### [P1] No filters/search/bulk on the 200-host table
- **What:** `hosts_table.tmpl` is a flat 14-column dump. No state filter, no free-text search, no sort, no bulk select. The only "find the problem" signal is the red pill.
- **Why it matters:** PRODUCT.md targets "scan a 200-host fleet in one glance." At 200 rows the failed host is a needle; Ctrl+F is the only power path. Heuristic 7 scores 1 largely because of this.
- **Fix:** Filter chip row above the table (`all / failed / ambiguous / provisioning / provisioned`) as `hx-get` links re-rendering `#hosts-table` with a filtered slice; a free-text `input` filtering by endpoint/serial/model. Default "failures first" sort. Defer bulk.
- **Suggested command:** `/impeccable optimize`

### [P2] Failed-action error buried and mistyped
- **What:** `host_detail.tmpl:58` — the error sits inside the steps `<summary>` styled as `.form-error` (a form-error class reused for an action error).
- **Why it matters:** The most important info on the row is behind a disclosure, truncated by summary layout, and semantically mis-classified.
- **Fix:** Render action errors in a dedicated `.action-error` class (danger-fg, full-width, above steps); auto-expand steps when error present; never reuse `.form-error` for non-form errors. (Largely subsumed by the P0 restructure, but the class/semantics point stands.)
- **Suggested command:** `/impeccable clarify`

## Persona Red Flags — primary action: scan a fleet, drill into a failing host

**Alex (power user):** No keyboard shortcuts (no `/` to focus search, no `g h/p/r` nav, no Esc beyond native `<details>`). No bulk actions on the hosts table. No filters — to find one failed host in 200 he must Ctrl+F. No "re-run last scan" (the scan form is always blank-targets). No deep-link to a filtered view to share with a teammate. He can drill into a failing host in 2 clicks but cannot triage a fleet efficiently. **Alex abandons the dashboard and curls the API.**

**Sam (a11y, screen reader + keyboard):** `:focus-visible` outline exists; pills convey state by color AND text (colorblind-safe). BUT: no `<caption>` or `scope`/`headers` on any table — the 14-col hosts table reads as a wall of unlabeled cells. The step log `<details>` inside a `<td>` is a screen-reader maze with no label relationship to the row's type/status/created-at. `← back to hosts` — the arrow is literal text the screen reader announces; should be `aria-hidden` on the glyph. No skip-to-content link. The rules form's `select` placeholder `— pick a profile —` is selectable/submittable (no `disabled`/`hidden`). **Sam can complete the flow keyboard-only, but the hosts table and steps-in-cell are real blockers.**

**Riley (project-specific — on-call NOC engineer at 3am, from PRODUCT.md):** 14-col table on a 13" laptop with no responsive collapse → columns cram to ~70px, `failed` pill visible but Endpoint/Serial/Last seen unreadable. No "failures first" sort → must visually scan 200 rows for red. Failed provision's step log behind a click in a cell — hostile at 3am one-handed. No theme toggle (light only fires on OS preference). No "what changed since last look" highlight. **Riley is the user PRODUCT.md describes, and the UI underserves him at the exact moment it matters.**

## Minor Observations

- `pre.manifest` has `overflow-x: auto` but no `max-height` — a large manifest pushes the page very long; `max-height: 60vh; overflow: auto`.
- `.count` copy "host(s)/action(s)/snapshot(s)" is lazy — use a pluralize helper (`3 hosts`/`1 host`).
- `shortID` (8 chars) on host detail's `h2`; full ID never shown anywhere — add a `<code>` full-ID row in the factlist.
- `.back-link` is the only way back from host detail — no breadcrumb showing which scan produced the host.
- `details.steps summary` has `cursor: pointer` but no `:hover` — doesn't feel interactive.
- Rules form: if `Profiles` is empty, the `select` shows only the placeholder and the operator can't proceed, but there's no inline "create a profile first" hint (heuristic 5).
- `scan_error.tmpl` is one line with no retry affordance.
- `dl.factlist` has 20 rows on host detail; consider grouping (Identity / Hardware / BMC / Timestamps) with sub-headings.
- The 11-step type scale has drift (11.2/11.5/12.5/12.8/13.1px…) — consolidate to a deliberate 1.125–1.2 ratio scale.
- Help/docs markdown prose leans on em-dashes as cadence — a targeted edit pass there.

## Questions to Consider

1. **If the fleet is calm at steady state and only the exception should draw the eye, why does every state get a colored pill?** Should `provisioned`/`discovered`/`available` recede to plain muted text and reserve pills for `failed`/`ambiguous` only — making the exception louder by shrinking the baseline?
2. **The host detail page is a stack of 4 equal-weight sections. At the moment a provision fails, what's the first thing the operator needs — and is that section above the fold?** Should the Actions section reorder to the top when the host is `failed`/`ambiguous`?
3. **What if the Actions list were a timeline (one action per row, steps as a full-width sub-block) instead of a table?** Does the table format earn its keep over a list at 20+ actions per host, or is the table an inherited shape that doesn't fit variable-length step logs?

---

**Verdict on "calm at steady state, loud at the exception":** achieved at the token layer (neutrals recede, only warn/danger loud), **not at the layout/attention layer** — every state gets an equally-weighted pill, the failed action's error is buried behind a disclosure in a table cell, no severity-based reordering. The exception is loud in color but quiet in layout.

**Verdict on "every interactive component has default/hover/focus/active/disabled/loading/error":** missing active, disabled, loading, and (for action errors) a proper error state. Only default/hover/focus-visible implemented.
