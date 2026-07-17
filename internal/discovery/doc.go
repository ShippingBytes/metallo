// Package discovery implements the out-of-band and in-band discovery
// pipeline: CIDR scan sweeps, Redfish ServiceRoot probing, the credential
// ladder, and serial/UUID-based reconciliation of scan results into Host
// rows, plus triggering the in-band deep-inspection ramdisk boot.
//
// See docs/02-architecture.md §3 (Discovery pipeline — the wedge) and
// docs/04-build-vs-reuse.md §5 item 1 (OOB discovery scanner is build day-1
// product code, built on bmclib primitives).
package discovery
