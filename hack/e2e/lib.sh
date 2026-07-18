# shellcheck shell=bash
# Shared helpers for the Prospect e2e lab. Sourced by up.sh / down.sh / smoke.sh.

E2E_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STATE_DIR="${E2E_DIR}/state"

# Everything is rootless: per-user libvirt.
LIBVIRT_URI="qemu:///session"
VIRSH=(virsh -c "${LIBVIRT_URI}")

NODE_PREFIX="prospect-node"
POOL_NAME="prospect-e2e"

# Redfish endpoint + BMC credentials (overridable, documented in README.md).
SUSHY_IP="${PROSPECT_BMC_IP:-127.0.0.1}"
SUSHY_PORT="${PROSPECT_BMC_PORT:-8000}"
BMC_USER="${PROSPECT_BMC_USER:-admin}"
BMC_PASS="${PROSPECT_BMC_PASS:-prospect0}"
REDFISH="http://${SUSHY_IP}:${SUSHY_PORT}"

log() { printf '>>> %s\n' "$*" >&2; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

# Make sure a per-user libvirt daemon answers on qemu:///session.
# Modern libvirt auto-spawns virtqemud on first connect; if that fails
# (e.g. stale sockets), fall back to starting a daemon ourselves.
ensure_session_libvirt() {
  if "${VIRSH[@]}" uri >/dev/null 2>&1; then
    return 0
  fi
  log "session libvirt not answering; starting a daemon"
  mkdir -p "${STATE_DIR}"
  if command -v virtqemud >/dev/null 2>&1; then
    virtqemud --daemon --timeout 0 >>"${STATE_DIR}/libvirtd.log" 2>&1 || true
  else
    libvirtd --daemon >>"${STATE_DIR}/libvirtd.log" 2>&1 || true
  fi
  for _ in $(seq 1 20); do
    if "${VIRSH[@]}" uri >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  die "could not reach ${LIBVIRT_URI} (see ${STATE_DIR}/libvirtd.log)"
}

# List currently defined lab domains (running or not), one per line.
lab_domains() {
  "${VIRSH[@]}" list --all --name 2>/dev/null | grep -E "^${NODE_PREFIX}-[0-9]+$" || true
}

# Authenticated curl against the sushy Redfish endpoint.
rf() { curl -sS -u "${BMC_USER}:${BMC_PASS}" "$@"; }
