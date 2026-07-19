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
