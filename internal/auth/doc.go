// Package auth implements Prospect's Phase 1 security surface
// (docs/02-architecture.md §6): OIDC as the only authentication source (we are
// a relying party and never store passwords), RBAC enforced in a single
// middleware chokepoint shared by the JSON API and the htmx UI, and an
// append-only audit log written for every mutating call.
//
// Three entry paths converge on one Principal in the request context:
//
//   - Bearer JWT — API clients present an OIDC id_token in Authorization:
//     Bearer; it is verified against the issuer's JWKS (coreos/go-oidc).
//   - Browser session — the UI runs the authorization-code + PKCE dance
//     against the issuer (Login/Callback), then carries an AES-GCM-sealed
//     cookie session (Logout clears it).
//   - Disabled — the --auth=disabled escape hatch injects an anonymous admin
//     principal and logs a prominent warning; every request is allowed.
//
// The Middleware is the one place roles are checked (viewer = safe methods
// only, admin = everything); handlers never re-check. AuditMiddleware wraps
// the same chokepoint and records POST/PUT/PATCH/DELETE with the resulting
// status. Inspection tokens (single-use, hashed) gate POST /api/v1/inspections
// on their own, independent of OIDC, so the ramdisk agent needs no user
// identity.
package auth
