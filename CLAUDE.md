# Prospect (working codename)

Standalone, discovery-first bare-metal provisioning control plane.
**Read `docs/` first** — 01 product brief, 02 architecture, 03 roadmap,
04 build-vs-reuse (stack + license policy). Docs are the source of truth;
update them when a decision changes.

## Hard rules

- Go + server-rendered htmx UI. **No React/Svelte/npm anywhere.** UI assets via go:embed.
- Single binary (`cmd/prospectd`, `--mode=server|agent|all`); keep `internal/` domain
  packages cleanly separated (seams = interfaces) so multi-binary delivery stays possible.
- Dependencies: permissive licenses only (0BSD/MIT/BSD/ISC/Apache-2.0). No GPL/LGPL/AGPL
  in-process. See docs/04 §2. Justify every new dependency.
- Plain SQL via pgx/sqlc; no ORM. Work queues = Postgres SKIP LOCKED; no broker.
- Module path `github.com/gianarb/prospect` is a placeholder until naming lands.

## Environment

- NixOS host. Dev env = `nix develop` (flake.nix). e2e/demo lab = QEMU VMs with
  sushy-tools as virtual Redfish BMCs — see hack/e2e/README.md. No real hardware assumed.
- Verify with `make build test lint` before declaring work done.
