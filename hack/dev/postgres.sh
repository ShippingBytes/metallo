#!/usr/bin/env bash
# Local Postgres for prospectd dev/tests — no Docker, just the postgresql_16
# binaries from the devShell (flake.nix), a throwaway data dir, and a
# non-default port so it never collides with a system Postgres.
#
# Usage:
#   hack/dev/postgres.sh start   # initdb (if needed) + start, create db `prospect`
#   hack/dev/postgres.sh stop    # stop it
#   hack/dev/postgres.sh status  # pg_ctl status
#
# Idempotent: start on an already-running instance is a no-op; stop on a
# stopped instance is a no-op. Data lives in hack/dev/state/pg (gitignored),
# so `rm -rf hack/dev/state` resets everything.
set -euo pipefail

DEV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STATE_DIR="${DEV_DIR}/state/pg"
PGDATA="${STATE_DIR}/data"
LOGFILE="${STATE_DIR}/pg.log"
SOCKET_DIR="${STATE_DIR}"

PGHOST="127.0.0.1"
PGPORT="5433"
PGDATABASE="prospect"

log() { printf '>>> %s\n' "$*" >&2; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

# Re-exec inside `nix develop` unless we're already in one, so this always
# uses the devShell's pinned postgresql_16 — never a host system Postgres of
# a different major version (PGDATA is not cross-version compatible). Works
# either way: `hack/dev/postgres.sh start` or
# `nix develop --command hack/dev/postgres.sh start`.
if [ -z "${IN_NIX_SHELL:-}" ]; then
  REPO_ROOT="$(cd "${DEV_DIR}/../.." && pwd)"
  if command -v nix >/dev/null 2>&1; then
    log "not in a nix devShell; re-execing inside 'nix develop'"
    exec nix develop "${REPO_ROOT}" --command "${BASH_SOURCE[0]}" "$@"
  fi
  if ! command -v pg_ctl >/dev/null 2>&1; then
    die "pg_ctl not found and 'nix' not available; run inside 'nix develop'"
  fi
fi

ctl() {
  pg_ctl -D "${PGDATA}" "$@"
}

is_initialized() {
  [ -f "${PGDATA}/PG_VERSION" ]
}

is_running() {
  ctl status >/dev/null 2>&1
}

do_init() {
  mkdir -p "${STATE_DIR}"
  if is_initialized; then
    return 0
  fi
  log "initializing PGDATA at ${PGDATA}"
  # No -U: initdb defaults the superuser name to the invoking OS user, which
  # matches pgx/libpq's default of using the OS user when a DSN omits one —
  # so the plain default DSN (postgres://127.0.0.1:5433/prospect) just works.
  initdb -D "${PGDATA}" -A trust --no-sync -E UTF8 >>"${LOGFILE}" 2>&1
}

do_start() {
  do_init
  if is_running; then
    log "postgres already running (PGDATA=${PGDATA})"
  else
    log "starting postgres on ${PGHOST}:${PGPORT} (PGDATA=${PGDATA})"
    ctl start -w -l "${LOGFILE}" -o "-p ${PGPORT} -c listen_addresses=${PGHOST} -c unix_socket_directories=${SOCKET_DIR}"
  fi

  # Idempotent create of the `prospect` database.
  if ! psql -h "${PGHOST}" -p "${PGPORT}" -d postgres -tAc \
      "SELECT 1 FROM pg_database WHERE datname = '${PGDATABASE}'" | grep -q 1; then
    log "creating database ${PGDATABASE}"
    createdb -h "${PGHOST}" -p "${PGPORT}" "${PGDATABASE}"
  fi

  log "ready: postgres://${PGHOST}:${PGPORT}/${PGDATABASE}?sslmode=disable"
}

do_stop() {
  if ! is_initialized || ! is_running; then
    log "postgres not running"
    return 0
  fi
  log "stopping postgres (PGDATA=${PGDATA})"
  ctl stop -m fast
}

do_status() {
  if ! is_initialized; then
    log "not initialized (${PGDATA} does not exist)"
    exit 1
  fi
  ctl status
}

case "${1:-}" in
  start)  do_start ;;
  stop)   do_stop ;;
  status) do_status ;;
  *)
    echo "usage: $0 {start|stop|status}" >&2
    exit 2
    ;;
esac
