// Package store owns Postgres access for prospectd's server mode: plain SQL
// via pgx/sqlc (no ORM), schema migrations, and the SKIP LOCKED work-queue
// primitives the reconciler and action engine build on. Postgres is the
// only stateful dependency in the deployment shape.
//
// See docs/02-architecture.md §1 (Deployment shape — "Postgres is the only
// stateful dependency... work queues are Postgres tables") and §8
// (Technology choices — DB access: pgx + sqlc; Work queue: Postgres SKIP
// LOCKED) and docs/04-build-vs-reuse.md §4 (Postgres row) and §5 item 4
// ("~500 lines" work queue is build, not reuse — a broker would violate the
// deployment story).
package store
