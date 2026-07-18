-- Schema v2: Phase 2 inspection ingestion (docs/notes/inspection-contract.md,
-- BINDING) — versioned hardware snapshots plus summary facts denormalized
-- onto hosts for the table/list views.

CREATE TABLE hardware_snapshots (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    host_id        uuid NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    taken_at       timestamptz NOT NULL DEFAULT now(),
    schema_version int NOT NULL,
    manifest       jsonb NOT NULL
);

-- Snapshot history is always read newest-first for one host (GetLatestSnapshot,
-- ListSnapshotsByHost); this index serves both without a sort.
CREATE INDEX hardware_snapshots_host_id_taken_at_idx
    ON hardware_snapshots (host_id, taken_at DESC);

-- Summary facts: the latest inspection's headline numbers, denormalized onto
-- the host row so the hosts list/table can render them without a join or a
-- second query per row. The full manifest lives in hardware_snapshots.
ALTER TABLE hosts
    ADD COLUMN cpu_arch     text,
    ADD COLUMN cpu_model    text,
    ADD COLUMN cpu_cores    int,
    ADD COLUMN memory_bytes bigint,
    ADD COLUMN disk_count   int,
    ADD COLUMN nic_count    int,
    ADD COLUMN gpu_count    int,
    ADD COLUMN inspected_at timestamptz;
