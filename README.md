# Metallo

*Working codename — rename pending (docs/03-roadmap.md).*

A standalone, discovery-first control plane for bare-metal fleets: point it
at your management network, and it finds, inventories, and provisions your
servers — one service plus Postgres, standards on every edge, no Kubernetes
required. See docs/01-product-brief.md for the full pitch.

## Status: pre-alpha

Phases 1–3 of the roadmap (docs/03-roadmap.md) have landed — discovery all
the way to provisioning:

- **Discover & inventory** (Phase 1) — live BMC discovery, an inventory API +
  operator UI, OIDC auth with RBAC and an audit log, and a CLI.
- **Deep inspection** (Phase 2) — boot an inspection ramdisk over Redfish
  virtual media and record typed hardware facts (CPU/memory/disk/NIC) as
  versioned snapshots.
- **Provisioning** (Phase 3) — HostProfiles, CEL PlacementRules with dry-run
  diffs, a Postgres SKIP LOCKED action engine and reconciler, and a ramdisk
  provision path that streams an OS image, seeds cloud-init, and boots to
  disk. The e2e "money demo" takes an empty virtual rack to an SSH-able
  Ubuntu fleet with zero per-host config (hack/e2e/README.md).

Not yet: production hardening — full custom-role RBAC, `decommission`
(verified wipe), an SSE event stream, server HA, and fleet-scale testing —
plus ecosystem adapters (Terraform, Cluster API, NetBox), i.e. Phases 4–5.
Expect breaking changes; nothing here is released or versioned yet.

## Get started

**[docs/quickstart.md](docs/quickstart.md)** takes you from a clone to a
logged-in UI, a discovered fleet (real BMCs or a hardware-free virtual lab),
and an inspected host with real CPU/memory/disk/NIC facts — every command
copy-pasteable. To drive the full path through provisioning to an SSH-able
Ubuntu host, run the virtual-lab demo in
[hack/e2e/README.md](hack/e2e/README.md).

## Documentation

- [docs/01-product-brief.md](docs/01-product-brief.md) — what this is and why
- [docs/02-architecture.md](docs/02-architecture.md) — system design, API & security, observability
- [docs/03-roadmap.md](docs/03-roadmap.md) — phased plan and exit criteria
- [docs/04-build-vs-reuse.md](docs/04-build-vs-reuse.md) — stack choices and dependency license policy
- [hack/e2e/README.md](hack/e2e/README.md) — the hardware-free virtual lab used for development and e2e tests

## License

Not yet chosen — a naming/licensing decision is a stated Phase 1 milestone
(docs/03-roadmap.md). Third-party dependencies are restricted to permissive
licenses (0BSD/MIT/BSD/ISC/Apache-2.0) regardless of what's picked for this
project (docs/04-build-vs-reuse.md §2). Do not consume, redistribute, or
build on this code until a license is in place.
