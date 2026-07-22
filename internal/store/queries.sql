-- sqlc query definitions (docs/02-architecture.md §8: "DB access: pgx +
-- sqlc, plain SQL migrations"). Generates internal/store/storedb via
-- `sqlc generate --file internal/store/sqlc.yaml` (run from repo root).

-- name: UpsertHost :one
-- state is intentionally not set here beyond the table default on insert:
-- lifecycle transitions are owned by the reconciler
-- (docs/02-architecture.md §2), never clobbered by a re-discovery upsert.
INSERT INTO hosts (
    endpoint, system_id, vendor, model, serial, power_state, health,
    bmc_fw, redfish_version, raw, last_seen
) VALUES (
    @endpoint, @system_id, @vendor, @model, @serial, @power_state, @health,
    @bmc_fw, @redfish_version, @raw, now()
)
ON CONFLICT (endpoint, system_id) DO UPDATE SET
    vendor          = EXCLUDED.vendor,
    model           = EXCLUDED.model,
    serial          = EXCLUDED.serial,
    power_state     = EXCLUDED.power_state,
    health          = EXCLUDED.health,
    bmc_fw          = EXCLUDED.bmc_fw,
    redfish_version = EXCLUDED.redfish_version,
    raw             = EXCLUDED.raw,
    last_seen       = now()
RETURNING *;

-- name: ListHosts :many
SELECT * FROM hosts ORDER BY first_seen DESC;

-- name: GetHost :one
SELECT * FROM hosts WHERE id = @id;

-- name: DeleteHost :execrows
-- Deleting a host cascades to its actions and inspection snapshots
-- (both host_id REFERENCES hosts(id) ON DELETE CASCADE). The service layer
-- (api.DeleteHost) guards against deleting a host with an in-flight action.
DELETE FROM hosts WHERE id = @id;

-- name: CreateScan :one
INSERT INTO scans (targets) VALUES (@targets)
RETURNING *;

-- name: FinishScan :one
UPDATE scans SET
    status          = @status,
    found_endpoints = @found_endpoints,
    found_systems   = @found_systems,
    error           = @error,
    finished_at     = now()
WHERE id = @id
RETURNING *;

-- name: GetScan :one
SELECT * FROM scans WHERE id = @id;

-- name: ListScans :many
SELECT * FROM scans ORDER BY started_at DESC;

-- name: FindHostBySystemID :one
-- Case-insensitive match against hosts.system_id, per
-- docs/notes/inspection-contract.md ("Server matches lower(system_uuid)
-- against lower(hosts.system_id)").
SELECT * FROM hosts WHERE lower(system_id) = lower(@system_id);

-- name: UpdateHostFacts :one
-- Denormalizes inspection summary facts onto the host row and flips state to
-- 'inspected' (from any prior state — re-inspection is allowed). last_seen is
-- intentionally untouched: that's discovery's signal, not inspection's.
UPDATE hosts SET
    cpu_arch     = @cpu_arch,
    cpu_model    = @cpu_model,
    cpu_cores    = @cpu_cores,
    memory_bytes = @memory_bytes,
    disk_count   = @disk_count,
    nic_count    = @nic_count,
    gpu_count    = @gpu_count,
    state        = 'inspected',
    inspected_at = now()
WHERE id = @id
RETURNING *;

-- name: InsertSnapshot :one
INSERT INTO hardware_snapshots (host_id, schema_version, manifest)
VALUES (@host_id, @schema_version, @manifest)
RETURNING *;

-- name: ListSnapshotsByHost :many
SELECT * FROM hardware_snapshots WHERE host_id = @host_id ORDER BY taken_at DESC;

-- name: GetLatestSnapshot :one
SELECT * FROM hardware_snapshots WHERE host_id = @host_id ORDER BY taken_at DESC LIMIT 1;

-- name: InsertAuditEntry :one
-- Append-only: the RBAC-chokepoint audit middleware calls this for every
-- mutating request and for login/logout (docs/02-architecture.md §6).
INSERT INTO audit_entries (principal, role, method, path, status, detail)
VALUES (@principal, @role, @method, @path, @status, @detail)
RETURNING *;

-- name: ListAuditEntries :many
-- Newest first, capped by @lim, for GET /api/v1/audit (admin only).
SELECT * FROM audit_entries ORDER BY at DESC LIMIT @lim;

-- name: CreateInspectionToken :one
-- Store only the SHA-256 hash; the plaintext is returned to the caller once
-- and never persisted.
INSERT INTO inspection_tokens (token_hash, created_by, expires_at)
VALUES (@token_hash, @created_by, @expires_at)
RETURNING *;

-- name: ConsumeInspectionToken :one
-- Atomic single-use: mark the token used only if it exists, is unexpired, and
-- has not been used before. No row returned => the token is invalid, expired,
-- or already spent. The WHERE clause makes concurrent double-spend impossible.
UPDATE inspection_tokens SET used_at = now()
WHERE token_hash = @token_hash
  AND used_at IS NULL
  AND expires_at > now()
RETURNING *;

-- name: CountHostsByState :many
-- Cheap COUNT ... GROUP BY for the prospect_hosts_by_state gauge
-- (docs/02-architecture.md §7); runs on every Prometheus scrape.
SELECT state, count(*) AS n FROM hosts GROUP BY state;

-- name: UpdateHostLabels :one
-- Full replacement of the labels map; the merge policy (system-owned auto
-- keys vs freeform user keys) is computed by the caller (internal/inventory,
-- internal/api) in Go, where it is testable.
UPDATE hosts SET labels = @labels WHERE id = @id
RETURNING *;

-- name: SetHostPinned :one
UPDATE hosts SET pinned = @pinned WHERE id = @id
RETURNING *;

-- name: SetHostState :one
-- Lifecycle transitions are owned by the reconciler/action engine
-- (docs/02-architecture.md §2); this is their single write path.
UPDATE hosts SET state = @state WHERE id = @id
RETURNING *;

-- name: SetHostDesiredProfile :one
UPDATE hosts SET desired_profile_id = @desired_profile_id WHERE id = @id
RETURNING *;

-- name: SetHostDesiredProfileIfUnset :one
-- The reconciler's rule-stamp: only fills an empty slot. A rule-driven CHANGE
-- of an existing desired profile is deliberately NOT applied here — that
-- requires explicit operator confirmation (docs/02 §2: "reprovisioning on
-- rule match change requires explicit confirmation"). No row returned means
-- the slot was already taken (or the host vanished).
UPDATE hosts SET desired_profile_id = @desired_profile_id
WHERE id = @id AND desired_profile_id IS NULL
RETURNING *;

-- name: MarkHostProvisioned :one
-- Terminal success of a provision action: what the reconciler compared as
-- "desired" is now what is on the disk.
UPDATE hosts SET state = 'provisioned', provisioned_profile_id = @provisioned_profile_id
WHERE id = @id
RETURNING *;

-- --- Host profiles (docs/02-architecture.md §2 HostProfile) ---

-- name: CreateProfile :one
INSERT INTO host_profiles (name, image_url, image_sha256, seed_user_data, description)
VALUES (@name, @image_url, @image_sha256, @seed_user_data, @description)
RETURNING *;

-- name: GetProfile :one
SELECT * FROM host_profiles WHERE id = @id;

-- name: ListProfiles :many
SELECT * FROM host_profiles ORDER BY name;

-- name: UpdateProfile :one
UPDATE host_profiles SET
    name           = @name,
    image_url      = @image_url,
    image_sha256   = @image_sha256,
    seed_user_data = @seed_user_data,
    description    = @description,
    updated_at     = now()
WHERE id = @id
RETURNING *;

-- name: DeleteProfile :execrows
DELETE FROM host_profiles WHERE id = @id;

-- --- Placement rules (docs/02-architecture.md §2 PlacementRule) ---

-- name: CreateRule :one
INSERT INTO placement_rules (name, priority, selector, profile_id)
VALUES (@name, @priority, @selector, @profile_id)
RETURNING *;

-- name: GetRule :one
SELECT * FROM placement_rules WHERE id = @id;

-- name: ListRules :many
SELECT * FROM placement_rules ORDER BY priority DESC, name;

-- name: UpdateRule :one
UPDATE placement_rules SET
    name       = @name,
    priority   = @priority,
    selector   = @selector,
    profile_id = @profile_id,
    updated_at = now()
WHERE id = @id
RETURNING *;

-- name: DeleteRule :execrows
DELETE FROM placement_rules WHERE id = @id;

-- --- Actions: the Postgres work queue (docs/02-architecture.md §1/§4) ---

-- name: CreateAction :one
INSERT INTO actions (host_id, type, created_by, token_hash)
VALUES (@host_id, @type, @created_by, @token_hash)
RETURNING *;

-- name: GetAction :one
SELECT * FROM actions WHERE id = @id;

-- name: ListActions :many
SELECT * FROM actions ORDER BY created_at DESC LIMIT @lim;

-- name: ListActionsByHost :many
SELECT * FROM actions WHERE host_id = @host_id ORDER BY created_at DESC;

-- name: ClaimQueuedAction :one
-- The engine's worker claim: oldest queued action, atomically flipped to
-- running. FOR UPDATE SKIP LOCKED makes concurrent workers (and concurrent
-- server replicas later) never double-claim and never queue behind each
-- other (docs/02-architecture.md §1: "work queues are Postgres tables").
UPDATE actions SET status = 'running', started_at = now()
WHERE id = (
    SELECT id FROM actions
    WHERE status = 'queued'
    ORDER BY created_at
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
RETURNING *;

-- name: SetActionTokenHash :one
-- The engine mints the per-action boot token at execution time (the
-- plaintext must exist when the boot ISO is built), storing only its hash.
UPDATE actions SET token_hash = @token_hash WHERE id = @id
RETURNING *;

-- name: AppendActionStep :one
-- steps is append-only: each entry is one {at, step, detail} object. The ||
-- jsonb concatenation appends without rewriting history.
UPDATE actions SET steps = steps || @step::jsonb WHERE id = @id
RETURNING *;

-- name: FinishAction :one
UPDATE actions SET status = @status, error = @error, finished_at = now()
WHERE id = @id
RETURNING *;

-- name: ReapStaleActions :many
-- Reap running actions whose started_at is older than the cutoff: the worker
-- that claimed them is gone (crashed, lost the DB, OOM-killed) and the row
-- would otherwise block its host forever (CountActiveActionsByHost counts
-- running as active). Flip to failed so the reconciler can re-enqueue.
-- Idempotent and safe across engine replicas.
UPDATE actions
SET status = 'failed', error = @error, finished_at = now()
WHERE status = 'running' AND started_at IS NOT NULL AND started_at < @cutoff
RETURNING *;

-- name: CountActiveActionsByHost :one
-- "Active" = queued or running. The reconciler never enqueues work for a host
-- that already has an action in flight.
SELECT count(*) FROM actions
WHERE host_id = @host_id AND status IN ('queued', 'running');

-- name: CountActionsByHostAndType :one
-- Used by the reconciler's auto-inspect: a host is auto-inspected at most
-- once — any prior inspect action (even a failed one) suppresses re-enqueue,
-- so a failing inspection can never become a silent boot loop (docs/02 §4).
-- Operators retry explicitly via POST /api/v1/hosts/{id}/actions.
SELECT count(*) FROM actions
WHERE host_id = @host_id AND type = @type;

-- name: CountActiveActions :one
-- The idempotency probe the fleet e2e uses: total in-flight work.
SELECT count(*) FROM actions WHERE status IN ('queued', 'running');

-- name: ActiveActionHostIDs :many
-- The host_ids that currently have a queued or running action, in one query.
-- The UI's hosts-table poll uses this to mark in-flight rows (so a re-inspect
-- triggered from the table shows a "running" indicator and suppresses the
-- trigger button without N per-host CountActiveActionsByHost probes).
SELECT host_id FROM actions WHERE status IN ('queued', 'running');
