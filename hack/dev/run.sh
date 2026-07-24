#!/usr/bin/env bash
# run.sh — the Metallo dev loop: build metallod + metalloctl, start the
# throwaway dev deps (Postgres + dex), and run metallod in the foreground
# with the flags that make the UI/API/auth/inspection-engine work out of the
# box. No virtual lab — bring one up with `hack/e2e/up.sh` (or use `make demo`
# for the whole thing) when you want to drive BMCs. Ctrl-C stops metallod,
# dex, and Postgres.
#
#   hack/dev/run.sh                     # default listen 127.0.0.1:8420
#   METALLO_LISTEN=127.0.0.1:9000 hack/dev/run.sh
#
# Override the engine URLs for non-lab setups:
#   METALLO_EXTERNAL_URL=http://mgmt.example:8420   # guest-reachable address
#   METALLO_LOCAL_URL=http://127.0.0.1:8420         # BMC-reachable address
#
# Run from anywhere; re-execs into `nix develop` if not already in one (so the
# devShell's go/dex/postgres are on PATH). Idempotent deps: re-running starts
# everything that isn't already up.
set -euo pipefail

DEV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${DEV_DIR}/../.." && pwd)"
STATE_DIR="${DEV_DIR}/state"

log() { printf '>>> %s\n' "$*" >&2; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

# Re-exec inside nix develop unless already in one (matches postgres.sh/dex.sh).
if [ -z "${IN_NIX_SHELL:-}" ] && command -v nix >/dev/null 2>&1; then
  log "not in a nix devShell; re-execing inside 'nix develop'"
  exec nix develop "${REPO_ROOT}" --command "${BASH_SOURCE[0]}" "$@"
fi

LISTEN="${METALLO_LISTEN:-127.0.0.1:8420}"
PORT="${LISTEN##*:}"
# external-url: address provisioning/inspection GUESTS reach the control plane
# on (baked into the ramdisk). The QEMU slirp lab's guests see the host as
# 10.0.2.2; for real hardware set METALLO_EXTERNAL_URL to a guest-reachable
# address. local-url: address BMCs fetch boot ISOs from (sushy is a host
# process here, so the listen address).
EXTERNAL_URL="${METALLO_EXTERNAL_URL:-http://10.0.2.2:${PORT}}"
LOCAL_URL="${METALLO_LOCAL_URL:-http://${LISTEN}}"

METALLOD_LOG="${STATE_DIR}/metallod-dev.log"
METALLOD_PID=""
CLEANED=0

cleanup() {
  [ "${CLEANED}" = 1 ] && return
  CLEANED=1
  set +e
  [ -n "${METALLOD_PID}" ] && kill "${METALLOD_PID}" 2>/dev/null
  "${DEV_DIR}/dex.sh" stop >/dev/null 2>&1 || true
  "${DEV_DIR}/postgres.sh" stop >/dev/null 2>&1 || true
  log "stopped metallod + dev deps"
}
trap cleanup EXIT INT TERM

log "building metallod + metalloctl"
mkdir -p "${REPO_ROOT}/bin"
( cd "${REPO_ROOT}" \
    && GOTOOLCHAIN=local go build -o bin/metallod ./cmd/metallod \
    && GOTOOLCHAIN=local go build -o bin/metalloctl ./cmd/metalloctl ) \
  || die "build failed"

"${DEV_DIR}/postgres.sh" start
"${DEV_DIR}/dex.sh" start

export METALLO_SESSION_KEY="${METALLO_SESSION_KEY:-dev-session-key-not-secret}"
export METALLO_AUTH_ADMIN_EMAIL="admin@metallo.lab"
export METALLO_AUTH_VIEWER_EMAIL="viewer@metallo.lab"

log "starting metallod on http://${LISTEN} (auth enabled; engine configured)"
"${REPO_ROOT}/bin/metallod" \
  --mode=all --listen "${LISTEN}" --log-level info \
  --oidc-issuer "http://127.0.0.1:5556" \
  --bmc-user "${METALLO_BMC_USER:-admin}" --bmc-pass "${METALLO_BMC_PASS:-metallo0}" \
  --external-url "${EXTERNAL_URL}" --local-url "${LOCAL_URL}" \
  >"${METALLOD_LOG}" 2>&1 &
METALLOD_PID=$!

for _ in $(seq 1 60); do
  curl -sf -o /dev/null "http://${LISTEN}/healthz" 2>/dev/null && break
  kill -0 "${METALLOD_PID}" 2>/dev/null || die "metallod exited early (see ${METALLOD_LOG})"
  sleep 0.5
done
curl -sf -o /dev/null "http://${LISTEN}/healthz" 2>/dev/null \
  || die "metallod not answering on http://${LISTEN} (see ${METALLOD_LOG})"

cat <<EOF

>>> Metallo dev server ready.
>>>
>>>   UI:        http://${LISTEN}/          (admin@metallo.lab / metallo-admin)
>>>   Health:    http://${LISTEN}/healthz
>>>   Log:       ${METALLOD_LOG}
>>>   Engine:    external-url=${EXTERNAL_URL}  local-url=${LOCAL_URL}
>>>              (inspect works once a BMC/lab is reachable — try: make demo)
>>>
>>>   In another terminal (inside nix develop):
>>>     export METALLO_SERVER="http://${LISTEN}"
>>>     export METALLO_TOKEN="\$(curl -sS -X POST http://127.0.0.1:5556/token -d grant_type=password -d username=admin@metallo.lab -d password=metallo-admin -d scope='openid email groups profile' -d client_id=metallo-ui | jq -r .id_token)"
>>>     ./bin/metalloctl hosts list
>>>
>>> Ctrl-C stops metallod, dex, and Postgres.
EOF

wait "${METALLOD_PID}"