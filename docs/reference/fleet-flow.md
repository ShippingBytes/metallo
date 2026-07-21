# Fleet flow — discovery to provision

A first-time visitor's orientation to what Prospect does with a fleet of
bare-metal hosts. This is the high-level companion to the architecture doc
(`docs/02-architecture.md`); for detailed grammar and semantics see the
other `docs/reference/` pages.

## The loop in one paragraph

Prospect **discovers** hosts through their BMCs, **inspects** them in-band
for full hardware facts, **places** them against placement rules to pick a
desired profile, and **provisions** them by writing that profile's disk
image to the host — then leaves them alone until an operator or a rule
change says otherwise.

## Stages

1. **Scan (out-of-band, zero-touch).** An operator POSTs a CIDR + credential
   set. The agent sweeps the range over Redfish (HTTPS 443) and records one
   `Host` row per BMC System it finds — vendor, model, serial, BMC firmware,
   power state, health. Re-scans reconcile by serial/UUID, so a cron is
   safe. New hosts land in the `discovered` state.

2. **Inspect (in-band, on demand).** The host is booted into a small
   inspection ramdisk over Redfish virtual media. The ramdisk agent POSTs a
   full hardware manifest back to the server: NICs + MACs + LLDP neighbors,
   disks (model, serial, SMART), CPU/NUMA, RAM, GPUs. The host moves to
   `inspected`; hardware snapshots are versioned so drift is diffable
   later. When `AutoInspect` is on (default), the reconciler does this
   automatically, once per host.

3. **Place.** Placement rules — CEL selectors over facts + labels, each
   bound to a profile with a priority — are evaluated against every
   `inspected` host. The winning profile is stamped into the host's
   `desired_profile_id`. Ties between disagreeing profiles park the host as
   `ambiguous` (nothing provisioned). An explicit per-host pin always beats
   rules.

4. **Provision.** When a host is `inspected` and its desired profile differs
   from what's already on disk, the reconciler enqueues a `provision`
   action. The host is booted into the same ramdisk, which writes the
   profile's disk image to disk, seeds cloud-init, and reboots into the OS.
   On success the host moves to `provisioned`.

## Where to look

- **Dashboard / Hosts page** — the fleet table; states and last-seen times
  tell you where each host is in the loop.
- **Rules page** — author placement rules and run a fleet dry-run diff
  (shows what a rule change would assign / change / clear before anything
  is written to disk).
- **Profiles page** — author the desired-state templates (disk image +
  cloud-init seed) that rules bind to.
- **Host detail page** — one host's facts, labels, action history with step
  logs, and the raw inspection manifest.

## Key invariants

- **Rules never auto-reprovision.** A rule change that would move an
  already-assigned host to a different profile surfaces as a pending diff
  (the dry-run panel); applying it takes an explicit operator action.
- **Provision is never silently retried.** A failed provision parks the
  host in `failed` with a full step log; a torn disk write is never
  re-attempted into a boot loop.
- **Pins beat rules.** A per-host pin (explicit desired profile) always
  wins; rule evaluation is skipped entirely for pinned hosts.
- **Ties park, never pick randomly.** Same-priority rules that disagree on
  the profile park the host as `ambiguous` until the tie is broken.