# Host lifecycle, actions, and the reconciler

This page is the reference for what a host's state means, what an Action and
its step log are, and why the reconciler does (and doesn't) do certain
things. The source of truth is the code: `internal/store/provisioning.go`
(states, action statuses, the step log, `SetHostDesiredProfileIfUnset`,
`MarkHostProvisioned`), `internal/actions/reconcile.go` (the control loop),
`internal/actions/inspect.go` (inspect gets one retry), and
`internal/actions/provision.go` (provision gets no retries).

## Host lifecycle states

States are *observations*, not commands — they are written by the
discovery path, the inspection ingestion path, the action engine, and the
reconciler, never by an operator directly.

| state          | meaning                                                                                       |
|----------------|-----------------------------------------------------------------------------------------------|
| `discovered`   | Found by a scan; has Redfish identity (endpoint, system id, vendor, model, serial) but no in-band facts. |
| `inspected`    | An inspection manifest has been recorded; the host has full hardware facts + labels.          |
| `provisioning` | A `provision` action is in flight (disk is being written).                                    |
| `provisioned`  | Provision succeeded; `provisioned_profile_id` is set.                                         |
| `failed`       | A `provision` action failed. The host stays here until an explicit operator action recovers it. |
| `ambiguous`    | The placement rules tied at the top priority and disagreed on the profile. The host is parked — nothing is provisioned until the tie is broken. |

## Actions and the step log

An **Action** is one tracked, one-shot operation against one host. Two
types exist today: `inspect` and `provision`. An action's lifecycle is:

```
queued → running → succeeded | failed
```

- `queued` — created, not yet claimed by an engine worker. The work queue
  is a Postgres table claimed via `SELECT ... FOR UPDATE SKIP LOCKED`,
  safe across concurrent workers/replicas.
- `running` — claimed and being executed.
- `succeeded` / `failed` — terminal.

Each action carries an **append-only step log**: a timestamped list of
`{at, step, detail}` entries the executor appends as it progresses
(`mint-token`, `build-iso`, `bmc-boot`, `await-manifest`, …). The timestamp
is stamped by the store, not the caller, so history can't be rewritten. A
failed action's step log is the primary diagnostic — it shows exactly where
the choreography broke.

`created_by` records who enqueued the action. `reconciler` is the special
principal for rule/reconciler-driven work; operator-driven actions carry the
operator identity.

## The reconciler

`Reconciler.Run` ticks on an interval (default 30s) and `ReconcileOnce`
walks every host:

1. **`discovered` → auto-inspect (once, ever).** When `AutoInspect` is on
   (server default), the reconciler enqueues an `inspect` action for each
   `discovered` host — but at most once ever per host
   (`CountActionsByHostAndType` guard) and never while another action is in
   flight. A flaky host can never become a silent boot loop.
2. **`inspected` / `ambiguous` → evaluate rules.** The placement engine is
   run over the host's latest facts + labels + pin:
   - **Matched** → the winning profile is stamped into
     `desired_profile_id` **only when that slot is NULL**
     (`SetHostDesiredProfileIfUnset`). A rule-driven *change* of an existing
     assignment is never auto-applied (see the "why didn't my rule change
     reprovision?" section below).
   - **Ambiguous** → the host is parked in `ambiguous` (tied rules disagree
     on the profile); nothing is provisioned.
   - **Pinned** → the pin beats rules; rule evaluation is skipped entirely.
   - **NoMatch** → nothing is stamped.
3. **Provision when `inspected` and desired ≠ provisioned.** When the host
   is observed `inspected` with a `desired_profile_id` that differs from
   `provisioned_profile_id` (or is unset), the reconciler enqueues a
   `provision` action — never while another action is in flight. Hosts
   already `provisioned` are **never** reprovisioned by rules.

## Retries: inspect yes, provision no

- **Inspect gets one automatic retry** (`inspectAttempts = 2`): inspection
  is read-only in-band work, and virtual-media boots do flake, so a single
  retry is safe and useful.
- **Provision gets NO automatic retries.** A failed provision parks the
  host in `failed` with the full step log. A torn disk write must never be
  silently re-attempted into a boot loop. Recovery is an explicit operator
  action (`POST /api/v1/hosts/{id}/actions` may reprovision hosts in
  `provisioned` or `failed`).

## "Why didn't my rule change reprovision my hosts?"

Because rules **never** auto-reprovision an already-assigned host. When a
rule change causes the engine to match a *different* profile than the one
currently assigned (`desired_profile_id`), the reconciler:

- logs a `pending rule diff` warning, and
- surfaces the diff through `POST /api/v1/rules/dry-run` (the fleet dry-run
  panel on the Rules page).

Applying that diff — reprovisioning hosts whose desired profile would
change — requires an explicit operator confirmation, never an automatic
disk wipe. This is the same principle that makes a pin beat rules and a
tied-priority match park the host as `ambiguous`: the system refuses to
take destructive disk-write action on the strength of a rule evaluation
alone once a host already has an assignment.