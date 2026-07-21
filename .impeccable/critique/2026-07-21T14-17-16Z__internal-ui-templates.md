---
target: internal/ui/templates/ (Prospect ops dashboard)
total_score: 31
p0_count: 1
p1_count: 2
timestamp: 2026-07-21T14-17-16Z
slug: internal-ui-templates
---
# Prospect UI — Design Critique (re-run)

**Method: dual-agent (A: design review · B: detector + rendered-HTML evidence)** · Target: `internal/ui/templates/`. Browser overlay skipped (no browser tool + no HMR). Detector on rendered HTML.

## Design Health Score (re-run)

| # | Heuristic | Score | Δ vs baseline (26) | Key Issue |
|---|-----------|-------|----|-----------|
| 1 | Visibility of System Status | 4 | +1 | Polls, action timeline auto-open on error, htmx-request button state, aria-current nav. Minor: no skeleton on table re-swap. |
| 2 | Match System / Real World | 3 | 0 | Ops terminology; `← back to hosts` plain; rules placeholder awkward. |
| 3 | User Control and Freedom | 2 | 0 | No undo, no cancel-scan/cancel-provision, no clear-filters button. Dry-run is the one control win. |
| 4 | Consistency and Standards | 3 | 0 | Pills/button/nav consistent; two error classes (.form-error vs .action-error) + .creds naming drift cancel the gain. |
| 5 | Error Prevention | 3 | +1 | Dry-run + server validation; placeholder option still selectable/submittable (422 round-trip). |
| 6 | Recognition Rather Than Recall | 3 | 0 | Inline help, filters visible, ActiveNav. No breadcrumbs on host detail. |
| 7 | Flexibility and Efficiency | 2 | +1 | Filters + search + failures-first sort give Alex a path. No shortcuts, no bulk, no pause-poll. |
| 8 | Aesthetic and Minimalist Design | 4 | +1 | Pills policy delivers "calm at steady state, loud at the exception." Dense but purposeful. |
| 9 | Error Recovery | 3 | +1 | P0 timeline: error full-width above steps, <details open> auto-expands. No retry/next-action CTA. |
| 10 | Help and Documentation | 4 | 0 | Contextual details.help on every page, goldmark-rendered, one click away. |
| **Total** | | **31/40** | **+5** | **Good (28–35)** |

## Anti-Patterns Verdict

**AI slop?** Not slop — reads as a hand-crafted ops instrument. Tells *for* intentionality: OKLCH seed-058 with a named mood; pills policy enforced via CSS specificity not template churn; collapsed inline help; dry-run diff with "never automatic" reassurance. No cream/sand bg, no gradient text, no glassmorphism, no hero-metric, no 01/02/03 eyebrows, no side-stripe, no display font in labels. One naming smell: `.creds` reused for non-credential rows.

**Deterministic scan** (exit 2, 15 findings = 3 rules × 5 pages; baseline was 12 = 3×4 — delta is scope, not regression): `single-font` ×5 (FP — two families defined, detector can't resolve `var(--font-body)`); `flat-type-hierarchy` ×5 (FP for register — dense ops view compresses the ramp; hierarchy carried by weight/case/opacity, which the detector can't see); `em-dash-overuse` ×5 (FP — table `—` null-cell placeholders + `<title>` separator intentional; the large counts on profiles/rules/host-detail are `|----|` markdown table separators in goldmark help/docs prose, conflated with U+2014 by the detector).

## Overall Impression

The P0 timeline + pills policy + P1 cluster moved the score from Acceptable to Good. The failed-provision moment — the product's emotional valley — is materially better: the error is full-width above an auto-opened step trail. The front that didn't move is control/flexibility (no undo/cancel/retry/shortcuts) and a lingering consistency drift (two error classes, `.creds` naming). The a11y blockers remain the clear P0.

## What's Working
1. Pills policy executed via CSS specificity — "calm at steady state, loud at the exception" made literal; the strongest design decision on the surface.
2. Inline contextual help on every page — goldmark-rendered, progressive disclosure done right.
3. Fleet dry-run diff panel — counts + "requires explicit confirmation, never automatic"; prevention and trust at the same moment.

## Priority Issues

- **[P0] a11y blockers (bundled)** — no `<table>` caption/`scope`/`headers`; no skip-to-content link; `← back to hosts` arrow glyph is literal text (not aria-hidden); rules `select` placeholder selectable/submittable (422 round-trip). → `/impeccable harden`
- **[P1] No undo/cancel/retry on destructive or in-flight actions** — failed action blocks show the error but no retry/next-action CTA; scans/provisions can't be cancelled; no undo on create-profile/rule. Needs action-engine/API work. → `/impeccable harden` (separate, larger front)
- **[P1] Rules select placeholder submittable** — `disabled selected hidden` + `required`. (Also part of P0.) → `/impeccable harden`
- **[P2] Two error classes + .creds naming drift** — `.form-error` vs `.action-error` for the same concept; `.creds` used for the rules form's priority+profile row (nothing to do with credentials). Unify to `.error`; rename `.creds` to `.form-row`. → `/impeccable polish`
- **[P2] No power path: shortcuts, bulk, pause-poll** — no `/` focus-search, no `g h/p/r` nav, no multi-select, no pause on `#hosts-table`. → `/impeccable optimize`
- **[P3] .count lines are noise AND a missed a11y fix** — replace `<p class="count">` with `<caption>` (fixes both noise + the table-caption a11y gap). → `/impeccable polish`

## Persona Red Flags

- **Alex (power user):** P1 filters/search/failures-first sort genuinely helped — can find the stuck host without scrolling 200 rows. Still fails: no keyboard shortcuts, no bulk host selection (can't assign a profile to 10 hosts at once), no pause-poll, no command palette. Dry-run panel is a win.
- **Sam (a11y):** P1 `aria-current` + complete button states + focus indicators helped. Still fails: 14-col hosts table has no `<caption>`/`scope`/`headers` (cell maze); no skip-to-content (tabs through nav every load); `← back to hosts` glyph is literal text; rules `select` placeholder submittable. Pills policy is fine for Sam (healthy states are text labels, not color-only).
- **Riley-ops (on-call, from PRODUCT.md):** failures-first sort is the single biggest win — the host that needs a human is at the top. Still fails: host detail puts a 20+ row factlist ABOVE Actions (ops cares about what happened, not what it is); no fleet-level "stuck hosts" widget; no per-host quick action from the table row.

## Minor Observations
`timeOrDash .FinishedAt` renders "finished —" for in-flight actions (odd wording — hide segment when FinishedAt nil); `.creds` semantic drift; host-detail factlist could group (identity/hardware/timestamps) or move to a side panel so Actions come first; `.count` "N host(s)" robotic → `<caption>`; dry-run "requires explicit confirmation" copy is great but the actual confirm mechanism lives elsewhere — confirm the operator can reach it from here.

## Questions to Consider
1. What if the failed row in the hosts table deep-linked directly to the failed action's step log (skip the 20-row factlist scroll)?
2. Does host detail need the full factlist above Actions, or could facts collapse to a side panel so Actions — the work — come first?
3. What would a pinned "stuck hosts" (failed+ambiguous) fleet-level section at the top of the dashboard look like — the full version of the failures-first sort?

---

**Score moved 26 → 31/40 (Acceptable → Good).** Detector: no regression (same 3 FP rules; the em-dash inflation is markdown table separators in help/docs prose). The P0 timeline + pills policy + P1 cluster account for the +5; control/flexibility (no undo/cancel/retry/shortcuts) and consistency (two error classes, .creds) are the next levers.
