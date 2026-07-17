// Package api owns HTTP route registration for prospectd: it builds the
// chi.Router that cmd/prospectd mounts and serves, and is the single place
// new endpoints get wired in as the surface grows toward the OpenAPI-first
// contract described below.
//
// See docs/02-architecture.md §6 (API & security) — REST+JSON, OpenAPI-first
// (spec as contract, CLI/UI/adapters generated from it), OIDC authn, RBAC
// authz enforced in one middleware chokepoint (not in handlers), append-only
// audit log, and an SSE /events stream. This package is where that
// chokepoint and route table live; today it only carries the liveness
// surface (GET /healthz, GET /version) used by orchestrators and operators
// to confirm a running build.
package api
