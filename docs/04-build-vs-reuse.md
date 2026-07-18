# Prospect — Build vs. Reuse, Stack & License Policy

Status: draft v0.1 — licenses spot-checked 2026-07-17; CI enforcement (below)
is the real guarantee, not this table.

## 1. Stack decision (confirmed)

- **Go, one repo, one module**, `go:embed` for all UI assets → **single binary**.
- **UI: server-rendered HTML + htmx** (htmx is 0BSD — the most permissive
  license in existence, ideal for embedding). Templates via `a-h/templ` (typed,
  compiled) or stdlib `html/template`. **No React/Svelte/npm toolchain in the
  build.** The UI consumes only the public REST API — it keeps the API honest.
- **Module discipline for later splitting:** `internal/` packages per domain
  (`discovery`, `bmc`, `inventory`, `rules`, `actions`, `registry`, `api`,
  `ui`, `agent`) with interfaces at the seams; `cmd/prospectd` composes them.
  Delivering separate server/agent/cli binaries later = new `cmd/` mains, no
  refactor. The ramdisk agent is already its own binary (`cmd/prospect-ramdisk`).

## 2. License policy

**Project license: BSD-3-Clause** (founder preference; noted below) — with one
consideration flagged: **Apache-2.0** adds an explicit patent grant, which has
weight in hardware-adjacent territory where vendors hold BMC/provisioning
patents, and is the CNCF default. Both are permissive and change *nothing*
about which dependencies we may use. Decide before the repo goes public.

**Dependency allowlist (in-process / linked):**

| Verdict | Licenses |
|---|---|
| Allowed | 0BSD, MIT, BSD-2, BSD-3, ISC, Apache-2.0 |
| Case-by-case (file-level copyleft) | MPL-2.0 |
| Never in-process | GPL, LGPL, AGPL, SSPL, BUSL |

- **GPL-via-exec exception:** GPL programs invoked as separate processes or
  shipped as separate boot artifacts are fine (no linking). Applies to **iPXE**
  (GPL-2.0, shipped as a boot artifact) and any future `smartctl`-style tool
  exec'd in the ramdisk. Each exception documented in this file.
- **Obligation:** shipping binaries embedding Apache/MIT/BSD code requires
  bundling their license texts/NOTICEs → generate with `go-licenses report`
  into an embedded `/licenses` page (nice touch: serve it in the UI).
- **Enforcement:** `google/go-licenses` check in CI against the allowlist;
  build fails on violation. Policy is code, not a wiki page.

## 3. Reuse map — BMC & hardware (the load-bearing choices)

| Concern | Reuse | License | Notes |
|---|---|---|---|
| **BMC abstraction / quirks** | ~~bmclib~~ → **gofish-direct** for the discovery/inventory data path (Phase 0 verdict, 2026-07-18 — see docs/notes/phase0-bmclib.md) | Apache-2.0 / BSD-3 | bmclib's host==one-system model broke on multi-system endpoints, returned empty inventory vs a compliant emulator, pins gofish v0.20, and drags MPL-2.0 transitive deps (hashicorp errwrap/go-multierror) into the tree. **Removed from go.mod**; the runnable evaluation is preserved at commit 776b0fe. bmclib remains a *candidate for per-host action paths* (power/boot/virtual-media vendor quirks) to be re-evaluated on real hardware in Phase 2+. |
| Redfish client | gofish (stmcginnis) | BSD-3 | Direct dependency now that bmclib is removed (was pinned at v0.20 by bmclib); the discovery/inventory walk and the per-host power/boot/virtual-media actions both talk gofish directly. On v0.23.0 — the v0.21+ line moved the `gofish/redfish` types under `gofish/schemas` (import + a few renamed symbols; no behavior change). |
| In-band hardware discovery | **ghw** (jaypipes) | Apache-2.0 | The Go answer to Chef's **Ohai** / Puppet's Facter: CPU/NUMA, memory, block, NIC, PCI/GPU (by PCI ID), BIOS/DMI — pure Go, ramdisk-friendly. |
| SMART data | smart.go (anatol) | MIT | Pure Go SATA/SCSI/NVMe — no smartctl needed in ramdisk. |
| GPU detail (NVML) | go-nvml (NVIDIA) | Apache-2.0 | Needs the NVIDIA driver present → **v1 ramdisk reports GPUs by PCI ID via ghw**; NVML depth (VBIOS, NVLink topology) is a later, driver-bundled ramdisk variant. |
| LLDP capture | gopacket | BSD-3 | Listen for LLDP frames on each NIC during inspection → switch/port truth. |
| DHCP/ProxyDHCP (iPXE fallback) | insomniacslk/dhcp | BSD-3 | Same library Tinkerbell's Smee is built on. ProxyDHCP = no fight with the site's real DHCP. |
| TFTP (legacy PXE chain) | pin/tftp | MIT | Tiny; only serves the iPXE binary. |
| Ramdisk build | **u-root** | BSD-3 | Go-native initramfs framework — aligns with a BSD posture and keeps ramdisk = Go, one toolchain. (buildroot as fallback if kernel/driver breadth demands it; it's a build tool, never linked.) |
| Boot firmware payload | iPXE | GPL-2.0 (exec exception) | Shipped artifact, not linked. |

**No standard exists for a hardware-facts format** (closest prior art: SMBIOS
as raw source, DMTF Redfish schemas for naming, Ironic's introspection JSON as
precedent). Decision: **define our JSON facts manifest, align field naming with
Redfish/DMTF where a corresponding property exists** — familiarity without
pretending an interop standard exists. Publishing the schema is cheap and makes
it *become* a de-facto format if the product wins.

## 4. Reuse map — artifacts, actions, platform

| Concern | Reuse | License | Notes |
|---|---|---|---|
| OCI pull/push (ORAS artifacts) | oras-go + go-containerregistry | Apache-2.0 | Client side: OS images, ramdisk, action images by digest. |
| Agent-side registry cache | go-containerregistry + own content-addressed disk store | Apache-2.0 | Pull-through cache is a modest build (~days). Full **zot** (Apache-2.0, has a minimal build) stays the documented option for users who want a real site-local mirror — external, not embedded. |
| Signature verification | sigstore/cosign libs | Apache-2.0 | Verify-only in agent; signing happens in users' CI. |
| Custom action runtime | runc/libcontainer | Apache-2.0 | Embedded in ramdisk agent; tink-worker-proven pattern. No full containerd — we need "run one OCI image", not a daemon. |
| zstd image streaming | klauspost/compress | Apache-2.0 + BSD-3 | The Go compression library. |
| Selectors | cel-go | Apache-2.0 | As specced. |
| OIDC (relying party) | coreos/go-oidc + x/oauth2 | Apache-2.0 / BSD-3 | We are an RP only — never a password store. |
| RBAC | **build** (thin) | — | roles × scopes is ~300 lines + tests in one middleware chokepoint. casbin (Apache-2.0) only if custom-policy demand emerges — don't start with a policy engine. |
| Observability | opentelemetry-go (+ prometheus exporter) | Apache-2.0 | As specced. |
| Postgres | pgx + sqlc; migrations: golang-migrate or jackc/tern | MIT | Plain SQL everywhere. |
| Work queue | **build** on `SKIP LOCKED` | — | ~500 lines; a broker dependency would violate the deployment story. |
| HTTP API | chi + oapi-codegen | MIT / Apache-2.0 | Spec-first as specced. |
| UI | htmx + templ | **0BSD** / MIT | Embedded via go:embed; SSE for live host-state updates fits htmx natively (`sse` extension). |
| Secrets at rest | stdlib crypto (AES-GCM envelope) | BSD-3 (Go) | No vault dependency in v1; KMS/Vault as pluggable KEK later. |
| Agent mTLS bootstrap | stdlib crypto/x509 | BSD-3 (Go) | Token → CSR → short-lived certs; no smallstep dependency needed. |

## 5. Build day-1 (our actual product code)

Nothing below has a reusable off-the-shelf answer — this list *is* the IP:

1. **OOB discovery scanner** — CIDR sweep, ServiceRoot probe, credential
   ladder, serial/UUID reconciliation (on bmclib primitives).
2. **Facts schema + manifest** — the published JSON format (Redfish-aligned).
3. **PlacementRule engine** — CEL evaluation, priorities, `ambiguous` parking,
   dry-run diff.
4. **Reconciler + Action engine** — state machine, bounded retries, step logs,
   Postgres queue.
5. **Quirks-as-data layer** — records keyed by (vendor, model, BMC fw) selecting
   bmclib drivers/overlays; generic fixes get contributed upstream to bmclib,
   the curated matrix stays our asset.
6. **Ramdisk agent** — glue over ghw/smart.go/gopacket, zstd image writer,
   netplan renderer, cloud-init seeder, runc action executor.
7. **HTMX UI, RBAC middleware, audit log** — thin, on the public API.

## 6. Dependency risks (watch list)

- **bmclib stewardship** — same Equinix-orbit risk as Tinkerbell. Mitigations:
  Apache-2.0 (forkable), our quirks *data* stays ours, gofish underneath is
  independently maintained. Phase 0 now explicitly evaluates bmclib vs
  gofish-direct on real hardware before we commit.
- **u-root kernel/driver breadth** — if exotic NIC/RAID drivers strain it,
  fall back to buildroot for the kernel+modules while keeping the Go agent.
- **go-nvml driver coupling** — accepted; deferred to a driver-bundled ramdisk
  variant rather than bloating the default one.
