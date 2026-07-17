# Prospect — Product Brief

> Working codename. "Prospecting" = going out and discovering metal. Rename freely.

## One-liner

A standalone, discovery-first control plane for bare-metal fleets: point it at your
management network, and it finds, inventories, and provisions your servers — one
service plus Postgres, standards on every edge, no Kubernetes required.

## The moment

Datacenter buildout is at a historic peak (AI capacity, sovereign clouds, colo
expansion). Every one of these builds hits the same wall: racks land, cabling is
done, and then a team spends weeks hand-registering BMCs in spreadsheets and gluing
together Ansible, vendor tools, and tribal knowledge before the first OS boots.
The existing open-source answers all assume you already have infrastructure to
run them on.

## The core inversion

Every incumbent has a prerequisite stack:

| Product | What you need before provisioning your first server |
|---|---|
| Metal3 | A running Kubernetes cluster + Ironic (OpenStack heritage) |
| Tinkerbell | Five cooperating services (Smee, Hegel, Tink, Rufio, HookOS) |
| beskar7 | Kubernetes + Cluster API |

Prospect inverts this: **the control plane is itself trivially operable.** One
deployable + Postgres. It runs *before* any other infrastructure exists, because
its job is to create that infrastructure. Kubernetes is a *consumer* of Prospect
(via a thin Cluster API adapter, later), never its runtime.

## The wedge: discovery-first

The demo that sells the product: rack lands → operator gives Prospect a management
CIDR and BMC credentials → minutes later the fleet exists in inventory — models,
serials, firmware levels, health — with **zero per-host declaration**. Incumbents
make you hand-declare every host before they'll acknowledge it exists.

Discovery also *creates the vocabulary orchestration uses*: every host carries
typed facts (arch, MAC OUIs, memory, GPUs) and labels, and **placement rules**
attach intent to them — "ARM hosts with NVIDIA DGX Spark OUIs get image X",
"Intel boxes with ≥1 TiB RAM run burn-in B". Declare rules once; every future
rack that lands gets discovered, matched, and provisioned with zero new config.

"From pallet to inventory in an afternoon; from inventory to SSH-able fleet in a day."

## What "simplicity" means (design principles)

Simplicity here is not "few features" — it is **built on standards, boring to
operate**:

1. **Standards at every boundary.** Down: Redfish (IPMI fallback for detection
   only). Up: REST + OpenAPI. Identity: OIDC against the org's existing IdP.
   Authorization: RBAC. Observability: OpenTelemetry. State: plain Postgres.
   Artifacts (OS images, ramdisk, custom actions): OCI registry the org already
   runs, bootc-aligned, cosign-verifiable. Selector expressions: CEL.
2. **One deployable.** A single binary that runs as control plane or as a
   lightweight site agent (same binary, different mode) for L2-adjacent duties.
   No message broker, no etcd, no sidecar zoo.
3. **Declarative core, honest actions.** Desired state per host with a
   reconciler; inherently one-shot operations (firmware update, reprovision,
   burn-in, power cycle) are explicit, tracked actions — not fake desired state.
4. **The vendor mess is our problem, not the user's.** A quirks layer absorbs
   Redfish divergence across Dell/HPE/Lenovo/Supermicro/ASRock. "Universal
   Redfish" is a polite fiction; we treat it as such from day one.
5. **Kube-ready, never Kube-required.** Adapters (CAPI provider, Terraform
   provider) are thin translations over the public API — proof the API is good.

## Target users

- **Primary:** platform/infra teams at GPU clouds and neoclouds standing up
  hundreds-to-thousands of nodes on tight timelines.
- **Secondary:** colo/hosting providers and enterprises with heterogeneous
  fleets (the quirks layer matters most here).
- **Tertiary (adoption funnel):** homelab / small-shop users — the single-binary
  story makes Prospect the thing people can actually try on three machines.

## Scope

**A host is "done" when:** firmware meets policy, the OS image is on disk,
network (bonds/VLANs) and disks are configured, cloud-init/ignition is seeded,
and the host is reachable over SSH. Everything above that line — cluster join,
app config — belongs to the tools the user already has (Ansible, CAPI, Terraform).

**Day-2 is on the roadmap, not out of scope:** firmware campaigns, config-drift
detection, decommission/wipe with audit trail. This is the gap none of the
incumbents own and the long-term moat; it lands after the day-1 core is solid.

**Non-goals:** OS configuration management, cluster lifecycle, DCIM replacement
(we integrate with NetBox, not compete), switch/fabric management (v1 reads LLDP,
it does not program switches).

## Differentiation summary

| | Prospect | Metal3 | Tinkerbell | beskar7 |
|---|---|---|---|---|
| Runs standalone | **yes — binary+Postgres** | no (needs K8s) | partially (many services) | no (needs K8s+CAPI) |
| Zero-touch discovery | **yes — CIDR scan** | no | no | no |
| Non-K8s payloads first-class | **yes** | awkward | yes | no |
| Vendor quirks handling | **explicit layer** | via Ironic (deep) | limited | "pure Redfish" bet |
| OIDC / RBAC / audit built in | **yes** | inherits K8s | no | inherits K8s |
| Day-2 (firmware, drift) | roadmap | partial | no | no |

## Open questions (decide before/at Phase 1)

- **Name + license/business model.** Recommendation: open-source core
  (Apache-2.0) + commercial tier for multi-site federation, SSO/audit at scale,
  and the curated quirks database — but this is a founder decision.
- **Hardware lab access.** The quirks layer is only as good as the hardware we
  test against. Need a plan: own bench (used Dell/SMC/HPE nodes), community
  compatibility matrix, or partner lab.
- **Scale target for v1.** Proposed: 1 site, 1,000 hosts, single Postgres —
  validate before designing multi-site federation.
