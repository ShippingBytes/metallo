#!/usr/bin/env bash
# demo.sh — Prospect in one command: build, stand up the dev deps (Postgres +
# dex) AND the virtual lab (N QEMU nodes behind sushy Redfish BMCs), then run
# prospectd in the foreground with the engine flags that make discovery AND
# inspection work out of the box. Ctrl-C tears down prospectd, the lab, dex,
# and Postgres.
#
#   hack/demo.sh            # default: 3 nodes, listen 127.0.0.1:8420
#   hack/demo.sh 1          # one node
#   make demo N=1
#
# Run from anywhere; re-execs into `nix develop` if not already in one (so the
# devShell's go/qemu/sushy/postgres are on PATH). See hack/e2e/README.md for
# the lab's hardware-free virtual BMCs.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEV_DIR="${SCRIPT_DIR}/dev"
E2E_DIR="${SCRIPT_DIR}/e2e"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

log() { printf '>>> %s\n' "$*" >&2; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

# Re-exec inside nix develop unless already in one (matches postgres.sh/dex.sh).
if [ -z "${IN_NIX_SHELL:-}" ] && command -v nix >/dev/null 2>&1; then
  log "not in a nix devShell; re-execing inside 'nix develop'"
  exec nix develop "${REPO_ROOT}" --command "${BASH_SOURCE[0]}" "$@"
fi

NODES="${1:-3}"
[[ "${NODES}" =~ ^[0-9]+$ ]] && [ "${NODES}" -ge 1 ] || die "usage: hack/demo.sh [N>=1]"

LISTEN="${PROSPECT_LISTEN:-127.0.0.1:8420}"
PORT="${LISTEN##*:}"
# In the QEMU slirp lab: guests reach the host (prospectd) at 10.0.2.2; sushy
# is a host process and fetches ISOs from the listen address. See
# docs/quickstart.md §3 for the rationale.
EXTERNAL_URL="${PROSPECT_EXTERNAL_URL:-http://10.0.2.2:${PORT}}"
LOCAL_URL="${PROSPECT_LOCAL_URL:-http://${LISTEN}}"

STATE_DIR="${E2E_DIR}/state"
PROSPECTD_LOG="${STATE_DIR}/prospectd-demo.log"
PROSPECTD_PID=""
CLEANED=0

cleanup() {
  [ "${CLEANED}" = 1 ] && return
  CLEANED=1
  set +e
  [ -n "${PROSPECTD_PID}" ] && kill "${PROSPECTD_PID}" 2>/dev/null
  "${E2E_DIR}/down.sh" --quiet >/dev/null 2>&1 || true
  "${DEV_DIR}/dex.sh" stop >/dev/null 2>&1 || true
  "${DEV_DIR}/postgres.sh" stop >/dev/null 2>&1 || true
  log "torn down: prospectd + lab + dex + postgres"
}
trap cleanup EXIT INT TERM

log "building prospectd + prospectctl"
mkdir -p "${REPO_ROOT}/bin"
( cd "${REPO_ROOT}" \
    && GOTOOLCHAIN=local go build -o bin/prospectd ./cmd/prospectd \
    && GOTOOLCHAIN=local go build -o bin/prospectctl ./cmd/prospectctl ) \
  || die "build failed"

"${DEV_DIR}/postgres.sh" start
"${DEV_DIR}/dex.sh" start

log "bringing up virtual rack (${NODES} node(s))"
"${E2E_DIR}/up.sh" "${NODES}"

export PROSPECT_SESSION_KEY="${PROSPECT_SESSION_KEY:-demo-session-key-not-secret}"
export PROSPECT_AUTH_ADMIN_EMAIL="admin@prospect.lab"
export PROSPECT_AUTH_VIEWER_EMAIL="viewer@prospect.lab"

log "starting prospectd on http://${LISTEN} (auth enabled; engine configured for the lab)"
"${REPO_ROOT}/bin/prospectd" \
  --mode=all --listen "${LISTEN}" --log-level info \
  --oidc-issuer "http://127.0.0.1:5556" \
  --bmc-user "${PROSPECT_BMC_USER:-admin}" --bmc-pass "${PROSPECT_BMC_PASS:-prospect0}" \
  --external-url "${EXTERNAL_URL}" --local-url "${LOCAL_URL}" \
  >"${PROSPECTD_LOG}" 2>&1 &
PROSPECTD_PID=$!

for _ in $(seq 1 60); do
  curl -sf -o /dev/null "http://${LISTEN}/healthz" 2>/dev/null && break
  kill -0 "${PROSPECTD_PID}" 2>/dev/null || die "prospectd exited early (see ${PROSPECTD_LOG})"
  sleep 0.5
done
curl -sf -o /dev/null "http://${LISTEN}/healthz" 2>/dev/null \
  || die "prospectd not answering on http://${LISTEN} (see ${PROSPECTD_LOG})"

cat <<EOF

>>> Prospect demo ready.
>>>
>>>   UI:        http://${LISTEN}/          (admin@prospect.lab / prospect-admin)
>>>   Redfish:   http://127.0.0.1:8000      (${NODES} sushy BMC(s), admin:prospect0)
>>>   Log:       ${PROSPECTD_LOG}
>>>
>>>   In another terminal (inside nix develop):
>>>     export PROSPECT_SERVER="http://${LISTEN}"
>>>     export PROSPECT_TOKEN="\$(curl -sS -X POST http://127.0.0.1:5556/token -d grant_type=password -d username=admin@prospect.lab -d password=prospect-admin -d scope='openid email groups profile' -d client_id=prospect-ui | jq -r .id_token)"
>>>     ./bin/prospectctl scans start --targets 127.0.0.1:8000 --cred admin:prospect0 --wait
>>>     ./bin/prospectctl hosts list
>>>     # lab nodes need >=1 GiB to boot the ramdisk; bump one, then:
>>>     #   virsh -c qemu:///session setmaxmem prospect-node-1 1048576 --config
>>>     #   virsh -c qemu:///session setmem prospect-node-1 1048576 --config
>>>     ./bin/prospectctl hosts inspect <id> --wait
>>>
>>> Ctrl-C tears down prospectd, the lab, dex, and Postgres.
EOF

wait "${PROSPECTD_PID}"