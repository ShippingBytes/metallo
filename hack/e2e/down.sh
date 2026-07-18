#!/usr/bin/env bash
# down.sh — tear down the virtual rack. Idempotent: safe to run at any time,
# in any partial state. Pass --quiet to suppress per-step logs (used by up.sh).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

[ "${1:-}" = "--quiet" ] && log() { :; }

# Kill sushy-emulator (and the smoke test's throwaway HTTP server) by pidfile.
for pidfile in "${STATE_DIR}/sushy.pid" "${STATE_DIR}/httpd.pid"; do
  if [ -f "${pidfile}" ]; then
    pid="$(cat "${pidfile}")"
    if kill -0 "${pid}" 2>/dev/null; then
      kill "${pid}" 2>/dev/null || true
      log "killed $(basename "${pidfile}" .pid) (pid ${pid})"
    fi
    rm -f "${pidfile}"
  fi
done

# Undefine lab domains — only if a session daemon is actually reachable
# (we never start one just to tear down; nothing persists without state/).
if "${VIRSH[@]}" uri >/dev/null 2>&1; then
  for dom in $(lab_domains); do
    "${VIRSH[@]}" destroy "${dom}" >/dev/null 2>&1 || true
    "${VIRSH[@]}" undefine "${dom}" --nvram >/dev/null 2>&1 \
      || "${VIRSH[@]}" undefine "${dom}" >/dev/null 2>&1 || true
    log "undefined ${dom}"
  done
  if "${VIRSH[@]}" pool-info "${POOL_NAME}" >/dev/null 2>&1; then
    "${VIRSH[@]}" pool-destroy "${POOL_NAME}" >/dev/null 2>&1 || true
    "${VIRSH[@]}" pool-undefine "${POOL_NAME}" >/dev/null 2>&1 || true
    log "removed storage pool ${POOL_NAME}"
  fi
fi

rm -rf "${STATE_DIR}"
log "state removed; rack is down"
