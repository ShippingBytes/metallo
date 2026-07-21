# Prospect — Architecture Specification

Status: draft v0.1 — decisions here are "strong defaults", revisit at phase
boundaries. Companion docs: `01-product-brief.md` (why), `03-roadmap.md` (when).

## 1. Deployment shape

One Go binary, two modes (Nomad-style server/client):

```
                    ┌────────────────────────────┐
   operators ──OIDC─▶  prospectd --mode=server   │
   API/CLI/UI ─REST─▶  (control plane)           │──── Postgres
                    └────────────┬───────────────┘
                                 │ mTLS, outbound from agent
              ┌──────────────────┼──────────────────┐
      ┌───────▼───────┐  ┌───────▼───────┐  ┌───────▼───────┐
      │ prospectd     │  │ prospectd     │  │ prospectd     │
      │ --mode=agent  │  │ --mode=agent  │  │ --mode=agent  │
      │ (site/pod A)  │  │ (site/pod B)  │  │ (site/pod C)  │
      └───┬───────────┘  └───────────────┘  └───────────────┘
          │ Redfish/HTTPS to BMCs · serves boot assets · DHCP/ProxyDHCP (optional)
      ┌───▼──────────────────────────────┐
      │ management network: BMCs, hosts  │
      └──────────────────────────────────┘
```

- **Server mode:** API, reconciler, scheduler for actions, state in Postgres.
  Stateless; HA = N replicas behind LB with Postgres leases for singleton work.
- **Agent mode:** runs adjacent to a management network. Executes BMC calls,
  serves inspection/provisioning boot assets (HTTP), optionally provides
  ProxyDHCP/TFTP for the iPXE fallback path. Connects *outbound* to the server
  (mTLS, bootstrap token) — no inbound holes into the management network.
- **Small deployments:** one process runs both modes (`--mode=all`). Three-node
  homelab = one binary + one Postgres.

Postgres is the only stateful dependency. No broker: work queues are Postgres
tables (`SELECT ... FOR UPDATE SKIP LOCKED`); this is proven to well beyond the
v1 scale target (1 site, 1,000 hosts).

## 2. Domain model

```
Site 1──* Host                     -- physical server, the central entity
Host 1──1 ObservedState            -- facts: structured, typed data from discovery/inspection
                                   --   (cpu.arch, memory.total_bytes, nics[].mac, pci_gpus[].description, …)
Host 1──* Label                    -- freeform user key/values (team=ml, rack=b12) + a few
                                   --   auto-derived from facts (vendor, arch, model)
Host 1──0..1 DesiredState          -- what the user wants (image, disks, network, firmware policy)
Host 1──* Action                   -- tracked one-shot operations (provision, fw-update, wipe…)
PlacementRule                      -- selector (over facts+labels) → HostProfile, with priority
Site 1──* DiscoveryScan            -- CIDR scan runs and their findings
BMCCredential *──* Host            -- credential sets, encrypted, tried in order at discovery
Image                              -- OS images as OCI artifacts: registry ref + digest + tags
HostProfile                        -- reusable DesiredState template ("gpu-worker", "storage")
Principal / Role / Binding         -- users (OIDC subjects) & service accounts, RBAC
AuditEntry                         -- append-only, every mutating call
```

### Facts, labels, and placement rules (fleet-level orchestration)

Discovery is what *creates* the vocabulary that orchestration uses — this is the
loop that makes discovery-first pay off:

- **Facts** are structured and typed, produced only by discovery/inspection
  (never user-editable). **Labels** are freeform user intent, plus a small set
  auto-derived from facts so the common case needs no expressions.
- **Selectors** are CEL expressions (a standard: Google-spec'd, used within
  Kubernetes, native Go) over facts and labels, for example:

  ```
  # "big-memory Intel boxes run the burn-in action"
  labels["vendor"] == "intel" && facts.memory.total_bytes >= TiB(1)
  ```

  The canonical selector grammar — the full `facts.*` schema, the `labels`
  map, the `oui()` / `KiB()` / `MiB()` / `GiB()` / `TiB()` helper functions,
  the auto-derived label keys, valid examples of increasing complexity, and
  the gotchas — lives in `docs/reference/cel-selectors.md`. `internal/rules`
  (`env.go`, `doc.go`, `engine_test.go`) is the code-level source of truth;
  the reference page is pinned to it.
- **PlacementRules** bind `selector → HostProfile` (or a recurring action) with
  an integer **priority**. The reconciler evaluates rules against every
  `available` host and stamps the winning profile into its DesiredState.
- **Conflicts are never resolved randomly:** highest priority wins; a tie
  between differing profiles parks the host in `ambiguous` (visible, alarmed)
  and provisions nothing. An explicitly set per-host DesiredState (a "pin")
  always beats rules. Rule changes show a **dry-run diff** ("this would
  reprovision 214 hosts") before apply — reprovisioning on rule match change
  requires explicit confirmation, never automatic disk wipes.

Host lifecycle (states are observations, not commands):

```
 discovered ──▶ inspected ──▶ available ──▶ provisioning ──▶ provisioned
     │              │             ▲              │                │
     └── unreachable┴─────────────┴── failed ◀───┴── (reprovision action)
                                  decommissioning ──▶ retired
```

Transitions are driven by the reconciler comparing `DesiredState` vs
`ObservedState`; `Action`s are explicit, auditable jobs with progress, logs, and
a terminal result. A `provision` is internally an Action created by the
reconciler when desired ≠ observed — one execution engine, two entry points.
The detailed semantics — each state, the action step log, retry policy
(inspect yes, provision no), and the "why didn't my rule change reprovision?"
answer — live in `docs/reference/lifecycle-states.md`; a first-time-visitor
overview is in `docs/reference/fleet-flow.md`.

## 3. Discovery pipeline (the wedge)

**Stage 1 — out-of-band, zero-touch (minutes for a /22):**
1. Operator POSTs a scan: CIDR(s) + ordered credential sets.
2. Agent sweeps the range: TCP 443 probe → `GET /redfish/v1` (unauthenticated
   ServiceRoot) → authenticated System/Manager/Chassis walk. Port 623 detect
   flags legacy IPMI-only boxes (registered, not managed, in v1).
3. Result: Host rows with vendor, model, serial, BMC firmware, MACs (as far as
   Redfish honestly reports), power state, health. Re-scans reconcile by
   serial/UUID — idempotent, safe on a cron.

**Stage 2 — in-band deep inspection (on demand / at first provision):**
1. Server asks agent to boot the host into the **inspection ramdisk** (~50 MB
   Linux initramfs + Go agent) — via Redfish virtual media primary, iPXE fallback.
2. Ramdisk agent POSTs a full manifest to the agent: NICs + MACs + **LLDP
   neighbors** (rack/switch-port truth), disks (model, serial, SMART), CPU/NUMA,
   RAM, GPUs (model, VBIOS, topology/NVLink), TPM, firmware inventory.
3. Host becomes `inspected`/`available`; hardware snapshots are versioned so
   drift is diffable later (day-2 foundation).

Same ramdisk binary handles inspection **and** provisioning — one image to
build, sign, and trust.

## 4. Provisioning flow

Trigger: `DesiredState` set — directly (pin), via `HostProfile`, or stamped by a
matching `PlacementRule`.

1. Reconciler creates a `provision` Action; agent boots the host into the ramdisk
   (virtual media → iPXE fallback, per quirks record).
2. Ramdisk agent: applies disk layout (partitioning, mdraid; LVM later) →
   streams the OS image from the agent's registry-backed cache
   (digest-verified, zstd) →
   writes network config (netplan/networkd rendering of desired bonds/VLANs —
   validated against LLDP truth from inspection) → seeds cloud-init/ignition
   NoCloud/config-drive → sets next-boot to disk → reboots. `kexec` direct into
   the target OS is a fast-path option (halves the reboot count).
3. Post-boot verification: agent (or server) confirms SSH/port reachability →
   host `provisioned`. Failure at any step → Action failed with step-level logs;
   host `failed`, never silently retried into a boot loop (bounded retries,
   explicit backoff, operator-visible).

DHCP-less by default (virtual media carries its own network config); the iPXE
path exists because virtual media is broken on a meaningful share of real BMCs.

## 4b. Artifact distribution: OCI everywhere

Every artifact Prospect moves is an **OCI artifact in a standard registry** —
the org's existing Harbor/ECR/GHCR/registry:

- **OS images** — aligned with the bootc / "bootable containers" direction;
  plain raw/qcow2 images travel as ORAS artifacts with media types. Referenced
  by digest, verifiable with sigstore/cosign.
- **The inspection/provisioning ramdisk itself** — versioned, signed, pulled by
  agents like any other artifact. Updating the ramdisk fleet-wide = pushing a tag.
- **Custom action images** — see below.

Agents mirror/cache blobs locally (registry blobs are plain HTTP range-friendly
content) so 300 hosts imaging concurrently pull from the rack-local agent, not
across the WAN. One distribution mechanism, one auth model (registry creds the
org already manages), one signing story.

### Action runner: built-in core, OCI for extensibility

- **Core steps are compiled into the ramdisk agent** (disk layout, image write,
  network config, cloud-init seed): no pull, no container runtime, nothing
  extra to fail on the happy path.
- **Custom actions are OCI images** executed by the ramdisk agent via an
  embedded runc/containerd-lite runtime (Tinkerbell's tink-worker proved this
  pattern): burn-in suites, vendor tools (racadm, nvidia-smi stress),
  site-specific validation. Contract: env vars in (host facts, action params),
  exit code + structured log out. Runs in the ramdisk phase or against the BMC
  from the agent — never inside the provisioned OS (that's the user's config
  management's job; scope boundary holds).
- **No workflow DSL in v1.** Profiles carry ordered pre/post-provision action
  hook lists. If demand proves out a real workflow surface later, the syntax is
  GitHub-Actions-style `steps:` (`uses`/`with`) — the most widely-read workflow
  format — *not* docker-compose, whose semantics (concurrent long-running
  services) contradict ordered steps.

## 5. The quirks layer

The load-bearing internal component. All BMC interaction goes through one
interface:

```go
type BMC interface {
    Inventory(ctx) (SystemInfo, error)
    PowerState(ctx) / SetPower(ctx, on|off|cycle)
    InsertVirtualMedia(ctx, isoURL) / EjectVirtualMedia(ctx)
    SetBootNext(ctx, pxe|cd|disk, persistent bool)
    FirmwareInventory(ctx) / UpdateFirmware(ctx, ...)   // day-2
}
```

- **Split verdict from the Phase 0 spike (2026-07-18, see
  docs/notes/phase0-bmclib.md): gofish-direct for the discovery/inventory data
  path; bmclib only as a candidate for per-host *actions* (power, boot,
  virtual media) pending real-hardware validation.** bmclib's host==one-system
  model breaks on multi-system/aggregator endpoints, its inventory came back
  empty against a compliant emulator, and v2.3.5 pins gofish v0.20 (blocking
  gofish upgrades). Per-vendor overlays for divergent behaviors — virtual-media
  insertion payloads, boot-override persistence, task-monitor polling,
  session-auth oddities — sit on whichever client owns that path. Generic
  fixes go upstream; the curated quirks data stays ours.
- **Quirks records** keyed by (vendor, model, BMC fw range) selected
  automatically at discovery; stored as data, not code, so the matrix can ship
  updates faster than releases and accept community contributions.
- Every driver runs against a **BMC simulator suite** in CI (recorded Redfish
  conversations from real Dell iDRAC / HPE iLO / Lenovo XCC / Supermicro /
  OpenBMC) — the compatibility matrix is a tested artifact and a published,
  marketable page.

## 6. API & security

- **REST + JSON, OpenAPI-first.** Spec is the contract; CLI (and later UI and
  Terraform/CAPI adapters) generated/built from it. Watchable event stream via
  SSE (`/events`) so adapters don't poll.
- **AuthN:** OIDC (auth code + PKCE for humans via CLI/UI; client-credentials
  for service accounts). No local password store.
- **AuthZ:** RBAC — roles (`viewer`, `operator`, `admin`, custom) bound to
  scopes (global / site / label-selector over hosts). Enforced in one middleware
  chokepoint, never in handlers.
- **Audit:** append-only log of every mutating call (who, what, before/after),
  exportable. Day one, not a retrofit — colos and enterprises buy this.
- **Secrets:** BMC credentials encrypted at rest (AES-GCM envelope; KMS/Vault
  pluggable later). Never returned by any API. Redfish sessions preferred over
  basic auth.
- **Transport:** agents authenticate to server via bootstrap token → mTLS cert
  issuance; boot assets served with short-lived signed URLs.

## 7. Observability

- OTel traces (scan sweeps, every Action step), metrics (hosts by state, action
  duration/success, BMC call latency+error by vendor — feeds the quirks work),
  structured logs. OTLP export; `/metrics` Prometheus endpoint too.
- Per-host **timeline** (state changes, actions, before/after) as an API object
  — "what happened to r12-u04 last night" is one call.

## 8. Technology choices

| Concern | Choice | Rationale |
|---|---|---|
| Language | Go, single module, split `internal/` domains | single static binary now, separate binaries later without refactor |
| BMC access | bmclib (over gofish) + own quirks overlays | don't rewrite vendor divergence Equinix already paid for |
| In-band discovery | ghw + smart.go + gopacket (LLDP) | the Ohai-equivalent stack, pure Go, ramdisk-friendly |
| DB access | pgx + sqlc, plain SQL migrations | boring, inspectable; no ORM |
| Work queue | Postgres `SKIP LOCKED` | no new infra; fine at v1 scale |
| API | OpenAPI spec-first (oapi-codegen) | contract for CLI/UI/adapters |
| Selectors | CEL (cel-go) | standard expression language over facts+labels; K8s-proven |
| Artifacts | OCI registry via ORAS; bootc-aligned OS images | reuse org's registry, digest+cosign verification |
| Custom actions | OCI images via embedded runc | tink-worker-proven pattern; core steps stay compiled-in |
| Ramdisk | u-root (BSD-3) + Go agent; buildroot fallback for driver breadth | one toolchain (Go), reproducible, signable |
| UI | server-rendered: htmx (0BSD) + templ, go:embed, reads public API only | no npm toolchain; SSE fits htmx natively; keeps API honest |

## 9. Explicitly deferred

Multi-site federation beyond "many agents, one server" · switch programming
(read LLDP only) · legacy IPMI *management* (detect+register only) · Windows/ESXi
images (Linux raw/qcow2 first) · secure-boot custom key enrollment (measure/report
TPM in v1, enforce later) · marketplace/self-service tenant portal (BMaaS tier
sits above the API later) · workflow DSL (profile action hooks first; GH-Actions
`steps:` syntax if/when demanded).

## 10. Riskiest assumptions (attack first)

1. **Redfish virtual media reliability** across real vendor firmware — iPXE
   fallback is the hedge. *Update 2026-07-18: full vmedia boot loop (insert →
   one-shot Cd override → power on → OVMF boots inspection ISO → manifest →
   poweroff) verified green in the sushy/QEMU lab with no fallback; real vendor
   firmware still unmeasured. First quirks entry found: sushy rewrites OVMF
   loader/nvram if `BootSourceOverrideMode` is PATCHed — we omit Mode. Ramdisk
   lesson: guest crng may never init (DHCP hangs on getrandom); production
   ramdisk needs virtio_rng/RDRAND-grade entropy before any key material.*
2. **Unauthenticated ServiceRoot probe** works broadly enough for the zero-touch
   demo (some sites disable it) — fallback: credentialed probe sweep.
3. **Postgres-as-queue at scale** — validate at 1k hosts with synthetic BMC sims
   before accepting bigger fleets.
4. **One ramdisk across hardware generations** (NIC/RAID drivers) — buildroot
   kernel config breadth; test matrix on the hardware bench.
