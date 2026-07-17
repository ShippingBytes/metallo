// Package actions implements the reconciler and Action execution engine:
// the state machine driving Host lifecycle transitions (DesiredState vs
// ObservedState comparison), bounded retries with explicit backoff,
// step-level logs, and the Postgres SKIP LOCKED work queue. Provisioning is
// internally an Action created by the reconciler — one execution engine,
// two entry points (explicit action or reconciler-driven).
//
// See docs/02-architecture.md §4 (Provisioning flow) and §4b (Artifact
// distribution / action runner: built-in core steps + OCI images for
// extensibility via embedded runc) and docs/04-build-vs-reuse.md §5 item 4
// (Reconciler + Action engine is build day-1 product code).
package actions
