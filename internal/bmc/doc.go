// Package bmc defines the single interface all BMC interaction goes
// through (Inventory, PowerState/SetPower, virtual media insert/eject,
// SetBootNext, firmware inventory/update) plus the quirks-as-data layer
// that selects vendor overlays on top of bmclib by (vendor, model, BMC
// firmware range).
//
// See docs/02-architecture.md §5 (The quirks layer) — the load-bearing
// internal component — and docs/04-build-vs-reuse.md §3 (bmclib is the
// foundation; generic fixes go upstream, the curated quirks matrix stays
// ours) and §6 (bmclib stewardship risk, Phase 0 validation against
// gofish-direct).
package bmc
