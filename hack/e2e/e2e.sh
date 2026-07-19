#!/usr/bin/env bash
# e2e.sh — the full Prospect vertical slice against the virtual rack:
#
#   up.sh N                 virtual rack: N UEFI VMs + sushy Redfish BMC
#   postgres.sh start       throwaway Postgres on 127.0.0.1:5433
#   build + run prospectd   --mode=all on a random free port, backgrounded
#   POST /api/v1/scans      discover the rack over Redfish
#   poll  /api/v1/scans/ID  until the scan finishes
#   assert /api/v1/hosts    exactly N hosts, vendor+serial populated
#   assert GET /            the HTML UI lists every discovered serial
#   re-POST the scan        hosts count STILL N (upsert), last_seen advanced
#
# Idempotent, non-interactive, honest exit code. Tears down prospectd,
# Postgres, and the lab on exit — even on failure — via an EXIT trap. Run it
# inside the nix devShell (or via `make e2e`), which provides qemu,
# sushy-emulator, and postgresql_16.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

DEV_DIR="$(cd "${E2E_DIR}/../dev" && pwd)"
REPO_ROOT="$(cd "${E2E_DIR}/../.." && pwd)"

NODES="${PROSPECT_E2E_NODES:-3}"
SCAN_TIMEOUT="${PROSPECT_E2E_SCAN_TIMEOUT:-60}" # seconds to wait for a scan
PGPORT=5433
PGDATABASE=prospect
DB_URL="postgres://127.0.0.1:${PGPORT}/${PGDATABASE}?sslmode=disable"

# Auth: a local dex OIDC issuer + two lab users. prospectd runs with auth
# ENABLED (the default); the API is exercised with bearer id_tokens obtained
# from dex via the password grant (docs/02-architecture.md §6).
DEX_ADDR="127.0.0.1:5556"
DEX_ISSUER="http://${DEX_ADDR}"
DEX_CLIENT_ID="prospect-ui"
ADMIN_USER="admin@prospect.lab";  ADMIN_PW="prospect-admin"
VIEWER_USER="viewer@prospect.lab"; VIEWER_PW="prospect-viewer"
ADMIN_TOKEN=""; VIEWER_TOKEN=""

PROSPECTD_DIR=""     # set once up.sh has (re)created STATE_DIR
PROSPECTD_PID=""
PROSPECTD_LOG=""
BASE=""

PASS=0; FAIL=0; RESULTS=()
record() { # record <PASS|FAIL> <name> [detail]
  local status="$1" name="$2" detail="${3:-}"
  RESULTS+=("$(printf '%-4s %s%s' "${status}" "${name}" "${detail:+ — ${detail}}")")
  if [ "${status}" = PASS ]; then PASS=$((PASS+1)); else FAIL=$((FAIL+1)); fi
  printf '%s: %s%s\n' "${status}" "${name}" "${detail:+ — ${detail}}"
}

cleanup() {
  set +e
  if [ -n "${PROSPECTD_PID}" ] && kill -0 "${PROSPECTD_PID}" 2>/dev/null; then
    kill "${PROSPECTD_PID}" 2>/dev/null
    wait "${PROSPECTD_PID}" 2>/dev/null
    log "stopped prospectd (pid ${PROSPECTD_PID})"
  fi
  "${DEV_DIR}/postgres.sh" stop >/dev/null 2>&1 && log "stopped postgres"
  "${DEV_DIR}/dex.sh" stop >/dev/null 2>&1 && log "stopped dex"
  "${E2E_DIR}/down.sh" --quiet >/dev/null 2>&1
  log "lab torn down"
}
trap cleanup EXIT

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

# --- setup: lab, postgres (reset to a clean db), prospectd -------------------
log "bringing up virtual rack (${NODES} node(s))"
"${E2E_DIR}/up.sh" "${NODES}" >/dev/null 2>&1 || die "lab up failed (run hack/e2e/up.sh ${NODES} to see why)"
PROSPECTD_DIR="${STATE_DIR}/prospectd"
PROSPECTD_LOG="${PROSPECTD_DIR}/prospectd.log"
mkdir -p "${PROSPECTD_DIR}"

log "starting postgres"
"${DEV_DIR}/postgres.sh" start >/dev/null 2>&1 || die "postgres start failed"

# Reset to a pristine database so counts are deterministic across repeated
# runs (each rack rebuild mints fresh system UUIDs — the host natural key).
log "resetting database ${PGDATABASE}"
psql -h 127.0.0.1 -p "${PGPORT}" -d postgres -v ON_ERROR_STOP=1 \
  -c "DROP DATABASE IF EXISTS ${PGDATABASE} WITH (FORCE);" >/dev/null || die "dropping db failed"
createdb -h 127.0.0.1 -p "${PGPORT}" "${PGDATABASE}" || die "creating db failed"

log "building prospectd"
( cd "${REPO_ROOT}" && go build -o "${PROSPECTD_DIR}/prospectd" ./cmd/prospectd ) || die "build failed"

PORT="$(free_port)"
BASE="http://127.0.0.1:${PORT}"

# Start dex first: prospectd contacts the issuer at startup. Register this
# run's callback so a browser login would also work (the assertions below use
# the password grant + the unauthenticated redirect, neither of which needs it).
log "starting dex (issuer ${DEX_ISSUER})"
PROSPECT_DEX_ADDR="${DEX_ADDR}" \
PROSPECT_DEX_REDIRECT_URIS="${BASE}/callback" \
  "${DEV_DIR}/dex.sh" start >/dev/null 2>&1 || die "dex start failed"

log "starting prospectd on ${BASE} (--mode=all, auth ENABLED)"
PROSPECT_DB_URL="${DB_URL}" \
PROSPECT_SESSION_KEY="e2e-session-key-not-secret" \
  "${PROSPECTD_DIR}/prospectd" \
  --mode=all --listen "127.0.0.1:${PORT}" --log-level info \
  --oidc-issuer "${DEX_ISSUER}" --oidc-client-id "${DEX_CLIENT_ID}" \
  --oidc-redirect-url "${BASE}/callback" \
  --auth-admin-email "${ADMIN_USER}" --auth-viewer-email "${VIEWER_USER}" \
  >"${PROSPECTD_LOG}" 2>&1 &
PROSPECTD_PID=$!

for _ in $(seq 1 60); do
  curl -sf -o /dev/null "${BASE}/healthz" 2>/dev/null && break
  kill -0 "${PROSPECTD_PID}" 2>/dev/null || die "prospectd exited early (see ${PROSPECTD_LOG})"
  sleep 0.25
done
curl -sf -o /dev/null "${BASE}/healthz" 2>/dev/null || die "prospectd not answering on ${BASE} (see ${PROSPECTD_LOG})"
log "prospectd healthy (pid ${PROSPECTD_PID})"

# --- obtain bearer tokens from dex (password grant) --------------------------
get_token() { # get_token <user> <pass> -> id_token on stdout
  curl -sS -X POST "${DEX_ISSUER}/token" \
    -d grant_type=password -d "username=$1" -d "password=$2" \
    -d "scope=openid email groups profile" -d "client_id=${DEX_CLIENT_ID}" \
    2>/dev/null | jq -r '.id_token // empty'
}
ADMIN_TOKEN="$(get_token "${ADMIN_USER}" "${ADMIN_PW}")"
VIEWER_TOKEN="$(get_token "${VIEWER_USER}" "${VIEWER_PW}")"
[ -n "${ADMIN_TOKEN}" ]  || die "could not obtain admin id_token from dex (see ${STATE_DIR}/dex/dex.log)"
[ -n "${VIEWER_TOKEN}" ] || die "could not obtain viewer id_token from dex"
log "obtained admin + viewer id_tokens from dex"

# --- helpers -----------------------------------------------------------------
TARGET="${REDFISH#http://}" # 127.0.0.1:8000
scan_body="{\"targets\":[\"${TARGET}\"],\"credentials\":[{\"username\":\"${BMC_USER}\",\"password\":\"${BMC_PASS}\"}]}"

# aget/apost: authenticated curl as admin (the full-privilege identity used for
# the discovery loop). code_get returns just the HTTP status for a GET.
aget()  { curl -sS -H "Authorization: Bearer ${ADMIN_TOKEN}" "$@"; }
code_get() { # code_get <url> [extra curl args...]
  local url="$1"; shift
  curl -sS -o /dev/null -w '%{http_code}' "$@" "${url}"
}

post_scan() { # -> scan id on stdout
  aget -X POST "${BASE}/api/v1/scans" -H 'Content-Type: application/json' \
    -d "${scan_body}" | jq -r '.id'
}

wait_scan() { # wait_scan <id> ; 0=completed 1=failed 2=timeout
  local id="$1" status budget=$((SCAN_TIMEOUT*2))
  for _ in $(seq 1 "${budget}"); do
    status="$(aget "${BASE}/api/v1/scans/${id}" 2>/dev/null | jq -r '.status // "?"')"
    case "${status}" in
      completed) return 0 ;;
      failed)    return 1 ;;
    esac
    sleep 0.5
  done
  return 2
}

# --- 0. auth gate: unauthenticated + RBAC before the discovery loop ----------
unauth_hosts="$(code_get "${BASE}/api/v1/hosts")"
if [ "${unauth_hosts}" = "401" ]; then
  record PASS "Unauthenticated GET hosts -> 401" "got ${unauth_hosts}"
else
  record FAIL "Unauthenticated GET hosts -> 401" "got ${unauth_hosts}"
fi

viewer_hosts_code="$(code_get "${BASE}/api/v1/hosts" -H "Authorization: Bearer ${VIEWER_TOKEN}")"
if [ "${viewer_hosts_code}" = "200" ]; then
  record PASS "Viewer GET hosts -> 200" "got ${viewer_hosts_code}"
else
  record FAIL "Viewer GET hosts -> 200" "got ${viewer_hosts_code}"
fi

viewer_scan_code="$(code_get "${BASE}/api/v1/scans" -X POST -H 'Content-Type: application/json' \
  -H "Authorization: Bearer ${VIEWER_TOKEN}" -d "${scan_body}")"
if [ "${viewer_scan_code}" = "403" ]; then
  record PASS "Viewer POST scans -> 403" "got ${viewer_scan_code}"
else
  record FAIL "Viewer POST scans -> 403" "got ${viewer_scan_code}"
fi

# UI: an unauthenticated browser navigation is redirected to /login (302), not
# served the hosts page.
ui_loc="$(curl -sS -o /dev/null -w '%{http_code} %{redirect_url}' "${BASE}/")"
if [[ "${ui_loc}" == 302*"/login" ]]; then
  record PASS "Unauthenticated GET / -> 302 /login" "${ui_loc}"
else
  record FAIL "Unauthenticated GET / -> 302 /login" "got '${ui_loc}'"
fi

# --- 1. first scan completes -------------------------------------------------
scan1="$(post_scan)"
if [ -z "${scan1}" ] || [ "${scan1}" = null ]; then
  record FAIL "First scan created" "POST /api/v1/scans returned no id"
else
  record PASS "First scan created" "id ${scan1:0:8}"
  if wait_scan "${scan1}"; then
    record PASS "First scan completes" "status completed"
  else
    record FAIL "First scan completes" "status $(curl -sf "${BASE}/api/v1/scans/${scan1}" | jq -r '.status // "?"')"
  fi
fi

# --- 2. hosts: exactly N, vendor+serial populated ----------------------------
hosts1="$(aget "${BASE}/api/v1/hosts" 2>/dev/null || echo '[]')"
count1="$(jq 'length' <<<"${hosts1}" 2>/dev/null || echo '?')"
if [ "${count1}" = "${NODES}" ]; then
  record PASS "Hosts count == ${NODES}" "${count1} host(s)"
else
  record FAIL "Hosts count == ${NODES}" "got ${count1}"
fi

incomplete="$(jq '[.[] | select((.vendor // "")=="" or (.serial // "")=="")] | length' <<<"${hosts1}" 2>/dev/null || echo '?')"
if [ "${incomplete}" = "0" ] && [ "${count1}" = "${NODES}" ]; then
  record PASS "Hosts have vendor+serial" "all ${count1} populated"
else
  record FAIL "Hosts have vendor+serial" "${incomplete} host(s) missing vendor or serial"
fi

# --- 3. HTML UI lists every discovered serial --------------------------------
# The bearer token authenticates the UI request too (the chokepoint accepts a
# bearer on any path; browsers use the session cookie instead).
html="$(aget "${BASE}/" 2>/dev/null || echo '')"
mapfile -t serials < <(jq -r '.[].serial' <<<"${hosts1}" 2>/dev/null || true)
missing_serial=""
for s in "${serials[@]}"; do
  [ -n "${s}" ] || continue
  grep -qF -- "${s}" <<<"${html}" || missing_serial="${s}"
done
if [ -n "${html}" ] && [ "${#serials[@]}" = "${NODES}" ] && [ -z "${missing_serial}" ]; then
  record PASS "UI HTML lists serials" "all ${#serials[@]} serial(s) present at GET /"
else
  record FAIL "UI HTML lists serials" "missing '${missing_serial:-<no html>}'"
fi

# --- 4. idempotency: re-scan, still N hosts, last_seen advanced --------------
before_seen="$(jq -r '[.[].last_seen] | max' <<<"${hosts1}" 2>/dev/null || echo '')"
sleep 1 # guarantee a visibly newer last_seen on upsert
scan2="$(post_scan)"
if wait_scan "${scan2}"; then
  record PASS "Second scan completes" "id ${scan2:0:8}"
else
  record FAIL "Second scan completes" "status $(curl -sf "${BASE}/api/v1/scans/${scan2}" | jq -r '.status // "?"')"
fi

hosts2="$(aget "${BASE}/api/v1/hosts" 2>/dev/null || echo '[]')"
count2="$(jq 'length' <<<"${hosts2}" 2>/dev/null || echo '?')"
if [ "${count2}" = "${NODES}" ]; then
  record PASS "Upsert idempotent (count still ${NODES})" "${count2} host(s) after re-scan"
else
  record FAIL "Upsert idempotent (count still ${NODES})" "got ${count2} (want ${NODES})"
fi

after_seen="$(jq -r '[.[].last_seen] | max' <<<"${hosts2}" 2>/dev/null || echo '')"
if [ -n "${before_seen}" ] && [ -n "${after_seen}" ] && [[ "${after_seen}" > "${before_seen}" ]]; then
  record PASS "last_seen advanced on re-scan" "${before_seen} -> ${after_seen}"
else
  record FAIL "last_seen advanced on re-scan" "before='${before_seen}' after='${after_seen}'"
fi

# --- 5. audit log records the scan POST as admin -----------------------------
# GET /api/v1/audit is admin-only (enforced in the chokepoint). It must show
# the POST /api/v1/scans call attributed to the admin principal.
audit="$(aget "${BASE}/api/v1/audit" 2>/dev/null || echo '[]')"
scan_audits="$(jq '[.[] | select(.method=="POST" and .path=="/api/v1/scans" and .principal=="'"${ADMIN_USER}"'")] | length' <<<"${audit}" 2>/dev/null || echo '0')"
if [ -n "${scan_audits}" ] && [ "${scan_audits}" -ge 1 ] 2>/dev/null; then
  record PASS "Audit log shows scan POST by ${ADMIN_USER}" "${scan_audits} entr(y|ies)"
else
  record FAIL "Audit log shows scan POST by ${ADMIN_USER}" "found ${scan_audits}"
fi

# Denied requests are rejected at the chokepoint (before the audit middleware),
# so the audit table holds only authorized mutations: the viewer's 403 scan
# attempt must NOT appear attributed to the viewer.
viewer_in_audit="$(jq '[.[] | select(.path=="/api/v1/scans" and .principal=="'"${VIEWER_USER}"'")] | length' <<<"${audit}" 2>/dev/null || echo '?')"
if [ "${viewer_in_audit}" = "0" ]; then
  record PASS "Viewer's denied scan absent from audit log" "0 viewer scan rows"
else
  record FAIL "Viewer's denied scan absent from audit log" "found ${viewer_in_audit}"
fi

# Admin-only: a viewer cannot read the audit log.
viewer_audit_code="$(code_get "${BASE}/api/v1/audit" -H "Authorization: Bearer ${VIEWER_TOKEN}")"
if [ "${viewer_audit_code}" = "403" ]; then
  record PASS "Viewer GET audit -> 403 (admin-only)" "got ${viewer_audit_code}"
else
  record FAIL "Viewer GET audit -> 403 (admin-only)" "got ${viewer_audit_code}"
fi

# --- summary -----------------------------------------------------------------
echo
echo "=== e2e summary ==="
for r in "${RESULTS[@]}"; do echo "  ${r}"; done
echo "  ---"
echo "  ${PASS} passed, ${FAIL} failed"
if [ "${FAIL}" -ne 0 ]; then
  echo "  --- prospectd log (tail) ---"
  tail -n 25 "${PROSPECTD_LOG}" 2>/dev/null | sed 's/^/  /'
  echo "  RESULT: FAIL"
  exit 1
fi
echo "  RESULT: PASS"
