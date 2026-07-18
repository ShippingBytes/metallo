-- Schema v1: hosts + scans (docs/02-architecture.md §2, §3).
--
-- gen_random_uuid() is built into Postgres core since v13 (no extension
-- required) — see https://www.postgresql.org/docs/13/release-13.html.

CREATE TABLE hosts (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    endpoint        text NOT NULL,
    system_id       text NOT NULL,
    vendor          text,
    model           text,
    serial          text,
    power_state     text,
    health          text,
    bmc_fw          text,
    redfish_version text,
    state           text NOT NULL DEFAULT 'discovered',
    first_seen      timestamptz NOT NULL DEFAULT now(),
    last_seen       timestamptz NOT NULL DEFAULT now(),
    raw             jsonb,
    UNIQUE (endpoint, system_id)
);

CREATE TABLE scans (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    targets         text[] NOT NULL,
    status          text NOT NULL DEFAULT 'running',
    found_endpoints int DEFAULT 0,
    found_systems   int DEFAULT 0,
    error           text,
    started_at      timestamptz NOT NULL DEFAULT now(),
    finished_at     timestamptz
);
