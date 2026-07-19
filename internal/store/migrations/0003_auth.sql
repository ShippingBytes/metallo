-- Schema v3: Phase 1 security (docs/02-architecture.md §6). Two tables:
--
--   audit_entries      append-only record of every mutating API/UI call plus
--                      login/logout, written by the RBAC-chokepoint audit
--                      middleware (internal/auth). "Day one, not a retrofit."
--   inspection_tokens  single-use bearer tokens minted by an admin and handed
--                      to the inspection ramdisk via the kernel cmdline; they
--                      authorize exactly one POST /api/v1/inspections. Only a
--                      SHA-256 hash is stored — the plaintext is returned once
--                      and never persisted (mirrors the "never store secrets"
--                      posture for BMC creds).

CREATE TABLE audit_entries (
    id        uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    at        timestamptz NOT NULL DEFAULT now(),
    principal text NOT NULL,
    role      text NOT NULL,
    method    text NOT NULL,
    path      text NOT NULL,
    status    int  NOT NULL,
    detail    jsonb
);

-- The audit log is read newest-first with a limit (GET /api/v1/audit); this
-- index serves that access pattern without a sort.
CREATE INDEX audit_entries_at_idx ON audit_entries (at DESC);

CREATE TABLE inspection_tokens (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    token_hash bytea NOT NULL,
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    used_at    timestamptz
);

-- Token use looks up by hash; the unique index makes that lookup an index
-- probe and guarantees no two tokens ever collide on the same hash.
CREATE UNIQUE INDEX inspection_tokens_token_hash_idx ON inspection_tokens (token_hash);
