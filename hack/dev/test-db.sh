#!/usr/bin/env bash
# Makefile-independent runner for the store integration test: starts a
# throwaway local Postgres, runs `go test ./internal/store/... -run
# Integration` against it with PROSPECT_TEST_DB_URL set, then stops Postgres
# — regardless of whether the tests passed.
#
# Usage: hack/dev/test-db.sh [extra go test args...]
set -euo pipefail

DEV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${DEV_DIR}/../.." && pwd)"

PGHOST="127.0.0.1"
PGPORT="5433"
PGDATABASE="prospect"

log() { printf '>>> %s\n' "$*" >&2; }

"${DEV_DIR}/postgres.sh" start

status=0
(
  cd "${REPO_ROOT}"
  # No user in the DSN: matches store.DefaultDSN; pgx then defaults to the
  # OS user, same as initdb's default superuser (see hack/dev/postgres.sh).
  PROSPECT_TEST_DB_URL="postgres://${PGHOST}:${PGPORT}/${PGDATABASE}?sslmode=disable" \
    go test ./internal/store/... -run Integration -v "$@"
) || status=$?

log "stopping postgres"
"${DEV_DIR}/postgres.sh" stop

exit "${status}"
