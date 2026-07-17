// Package rules implements PlacementRule evaluation: CEL selectors over
// facts and labels, priority-ordered matching against every "available"
// host, ties parked as "ambiguous" (never resolved randomly), per-host
// DesiredState pins always winning over rule matches, and dry-run diffs
// before a rule change is allowed to reprovision hosts.
//
// See docs/02-architecture.md §2 ("Facts, labels, and placement rules" —
// fleet-level orchestration) and docs/04-build-vs-reuse.md §5 item 3
// (PlacementRule engine is build day-1 product code) and §8 (cel-go as the
// selector language).
package rules
