// Package inventory owns Host ObservedState: the structured, typed facts
// produced only by discovery/inspection (cpu.arch, mem.bytes, nic[].mac/oui,
// gpu[].model, …), the versioned hardware-snapshot history that makes drift
// diffable, and the auto-derived labels (vendor, arch, mac-oui) fed by those
// facts.
//
// See docs/02-architecture.md §2 (Domain model — ObservedState, Facts,
// labels) and docs/04-build-vs-reuse.md §5 item 2 (facts schema + manifest
// is build day-1 product code, Redfish/DMTF-aligned field naming).
package inventory
