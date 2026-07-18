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
