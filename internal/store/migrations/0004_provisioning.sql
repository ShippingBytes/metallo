-- Schema v4: Phase 3 provisioning core (docs/02-architecture.md §2/§4,
-- docs/03-roadmap.md Phase 3, docs/notes/provisioning-contract.md).
--
--   host_profiles    reusable DesiredState templates ("gpu-worker"): the OS
--                    image (URL + sha256 of the uncompressed bytes, per the
--                    provisioning contract) plus an optional cloud-init
--                    user-data Go text/template rendered per host at
--                    provision time (fields under .Host).
--   placement_rules  CEL selector (validated with internal/rules.Compile on
--                    every write) -> host_profile, with an integer priority.
--                    Highest priority wins; disagreeing ties park the host
--                    as 'ambiguous' (docs/02 §2).
--   actions          the work queue + audit trail of one-shot operations
--                    (inspect | provision). Claimed by the action engine via
--                    SELECT ... FOR UPDATE SKIP LOCKED (docs/02 §1: work
--                    queues are Postgres tables, no broker). steps is an
--                    append-only jsonb array of {at, step, detail} — the
--                    step-level log docs/02 §4 requires for every failure.
--                    token_hash stores the SHA-256 of the per-action boot
--                    token (never the plaintext) that authenticates the
--                    ramdisk agent's status reports and seed fetch.
--
-- hosts grows the Phase 3 lifecycle columns: desired_profile_id (stamped by
-- the reconciler when a rule matches, or set explicitly), pinned (an explicit
-- per-host DesiredState pin always beats rules), labels (freeform user
-- key/values merged with a small system-owned auto-derived set: vendor, arch,
-- model — see internal/inventory), and provisioned_profile_id (what is
-- actually on the disk, set only when a provision action succeeds).
--
-- Host states after this migration:
--   discovered -> inspected -> provisioning -> provisioned
-- plus 'failed' (a provision action failed; never silently retried) and
-- 'ambiguous' (rule tie; parked, alarmed, nothing provisioned).

CREATE TABLE host_profiles (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name           text NOT NULL UNIQUE,
    image_url      text NOT NULL,
    image_sha256   text NOT NULL,
    seed_user_data text,
    description    text,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE placement_rules (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL UNIQUE,
    priority   int  NOT NULL DEFAULT 0,
    selector   text NOT NULL,
    profile_id uuid NOT NULL REFERENCES host_profiles(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE actions (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    host_id     uuid  NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    type        text  NOT NULL, -- inspect | provision
    status      text  NOT NULL DEFAULT 'queued', -- queued|running|succeeded|failed
    steps       jsonb NOT NULL DEFAULT '[]',
    error       text,
    created_by  text  NOT NULL DEFAULT '',
    token_hash  bytea,
    created_at  timestamptz NOT NULL DEFAULT now(),
    started_at  timestamptz,
    finished_at timestamptz
);

-- The engine claims the oldest queued action (ORDER BY created_at ... FOR
-- UPDATE SKIP LOCKED); the partial index keeps that probe cheap even when the
-- table accumulates a long terminal-state history.
CREATE INDEX actions_queued_idx ON actions (created_at) WHERE status = 'queued';

-- Host detail pages and the reconciler's has-active/has-any checks read a
-- host's actions newest-first.
CREATE INDEX actions_host_id_created_at_idx ON actions (host_id, created_at DESC);

ALTER TABLE hosts
    ADD COLUMN desired_profile_id     uuid REFERENCES host_profiles(id) ON DELETE SET NULL,
    ADD COLUMN provisioned_profile_id uuid REFERENCES host_profiles(id) ON DELETE SET NULL,
    ADD COLUMN pinned                 bool  NOT NULL DEFAULT false,
    ADD COLUMN labels                 jsonb NOT NULL DEFAULT '{}';
