# Prospect — Implementation Roadmap

Phases are gated by a **demo**, not a feature list — each one ends with something
you can show to a design partner. Order attacks the riskiest assumptions first
(see §10 of the architecture spec).

## Phase 0 — De-risking spike: `prospect scan` (1–2 weeks)

A throwaway-quality CLI that proves the wedge and measures the biggest risk.

- CIDR sweep → Redfish probe → credentialed inventory walk → table/JSON output.
- Against every BMC we can access (real + vendor Redfish simulators: Dell, HPE,
  Supermicro, OpenBMC/sushy-tools): record success/divergence for ServiceRoot
  probe, inventory fields, **virtual media insert**, boot-override persistence.
- Build the spike **on bmclib** — this doubles as the adopt/reject evaluation:
  note every place it needed a workaround vs raw gofish.
- **Exit criteria:** a filled-in compatibility spreadsheet; go/no-go on
  "virtual-media-primary" (if <70% of tested BMCs handle it, iPXE gets promoted
  to co-primary and the agent's DHCP duties move up a phase); go/no-go on
  bmclib as the quirks foundation.
- Demo: `prospect scan 10.10.0.0/24 --creds creds.yaml` → fleet table in minutes.

## Phase 1 — Inventory product (MVP core) (~6 weeks)

The smallest thing a design partner runs in a real buildout.

- `prospectd` server: Postgres schema + migrations, OpenAPI-first REST, host
  model, discovery scans as tracked jobs, re-scan reconciliation by serial/UUID.
- Agent mode + mTLS bootstrap; scans execute on agents.
- OIDC login (CLI auth-code+PKCE), two roles (viewer/admin), audit log, OTel.
- CLI: `scan`, `hosts list/get`, `sites`, `creds`.
- **Exit criteria:** a third party stands it up from docs in <1 hour and
  inventories a real management network. **This alone is a useful product** —
  live BMC inventory with auth and audit.

## Phase 2 — Deep inspection (~4 weeks)

- Inspection ramdisk (buildroot/u-root + Go agent), served by agent; boot via
  Redfish virtual media with quirks overlays; iPXE/ProxyDHCP fallback path.
- Manifest: NICs/MACs/LLDP, disks+SMART, CPU/NUMA, RAM, GPUs+topology, TPM —
  stored as typed **facts**; auto-derived labels (vendor, arch, mac-oui) +
  user labels; CEL selectors power `hosts list --where`.
- Ramdisk pulled/versioned as an OCI artifact from the org's registry.
- Versioned hardware snapshots (drift-diff foundation); `hosts inspect` action
  with step-level progress/logs.
- **Exit criteria:** inspect 50+ heterogeneous hosts unattended; LLDP data
  correctly maps hosts to switch ports.
- Demo: rack → scan → inspect → searchable inventory incl. "which hosts have
  H100s on fw X connected to leaf-3".

## Phase 3 — Provisioning (~6–8 weeks) → **this is v0.1.0**

- DesiredState + HostProfile, reconciler, Action engine (bounded retries,
  step logs, no silent boot loops).
- PlacementRules: CEL selector → profile, priority, `ambiguous` on ties,
  dry-run diff before apply, pins beat rules.
- OS images as OCI artifacts (ORAS pull, digest verify, agent-local cache).
- Ramdisk provisioning path: disk layout (partitions, mdraid) → checksummed
  zstd image streaming → netplan bonds/VLANs → cloud-init/ignition seed →
  boot-to-disk (kexec fast path) → SSH reachability verification.
- Image registry (URL+checksum+tags), agent-side asset cache.
- **Exit criteria:** 20 hosts from `discovered` → SSH-able Ubuntu in one
  unattended run, including one deliberately induced failure that lands in
  `failed` with a readable step log.
- Demo (the money demo): declare two placement rules → empty rack → discovered,
  matched, provisioned fleet with zero per-host config.

## Phase 4 — Production hardening (~4 weeks)

- Full RBAC (custom roles, site/label scopes), service accounts.
- Power/boot actions, `reprovision`, `decommission` (verified wipe + audit
  record + `retired`).
- Custom actions as OCI images (embedded runc in ramdisk; burn-in / vendor-tool
  use cases) with pre/post-provision hooks on profiles.
- SSE event stream; server HA (leases); scale test: 1,000 simulated BMCs on one
  Postgres; published compatibility matrix v1.
- **Exit criteria:** a design partner runs it for two weeks without a Prospect
  engineer on the call.

## Phase 5 — Ecosystem adapters (~4–6 weeks, parallelizable)

- **Terraform provider** (first — broadest non-K8s audience; hosts/profiles/
  images as resources).
- **Cluster API infrastructure provider** — thin: CAPI Machine → Prospect
  DesiredState + cloud-init from CAPI bootstrap. This is the "Kube-ready, not
  Kube-required" proof and the direct answer to Metal3/beskar7 comparisons.
- NetBox sync (export inventory; import rack/location metadata).

## Beyond (direction, not commitment)

Day-2 as the moat: firmware campaigns (rolling, canaried), config/BIOS drift
detection on the versioned snapshots, disk-health fleet views, RMA workflow.
Then: multi-site federation, BMaaS/tenant tier, secure-boot enforcement.
Commercial line (if OSS core route is chosen): core through Phase 5 is
Apache-2.0; day-2 campaign automation, federation, and the curated quirks feed
are the paid tier.

## Cross-cutting workstreams

- **Hardware bench** (start Phase 0): acquire/borrow at least one each of Dell
  (iDRAC9+), HPE (iLO5+), Supermicro, Lenovo, + one OpenBMC box; wire recorded
  Redfish conversations into CI simulators. The quirks matrix is a product
  asset — publish it.
- **Docs-as-product** (start Phase 1): the <1-hour quickstart is a feature with
  an owner, tested in CI against a fresh VM.
- **Naming/licensing decision** — needed before anything public (Phase 1 end).

## Suggested next concrete steps

1. Decide name + license posture (blocks repo going public, nothing else).
2. Start Phase 0 spike: Go module, `scan` command, sushy-tools + vendor
   simulators in docker-compose for the first compatibility rows.
3. Source 2–3 bench machines (used R640/DL360/SMC off eBay is enough to start).
4. Line up one design partner with a real buildout for Phase 1 feedback.
