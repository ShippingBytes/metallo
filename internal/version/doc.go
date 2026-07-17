// Package version holds build-time identity for the prospectd binary:
// version, commit, and build date, injected via -ldflags at build time
// (see the Makefile's "build" target). It backs the GET /version endpoint
// and the mode/version fields on GET /healthz.
//
// See docs/02-architecture.md §1 (Deployment shape) — one binary, two modes
// (server/agent), version reporting is how operators confirm which build is
// running on which role across a fleet.
package version
