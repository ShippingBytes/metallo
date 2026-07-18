#!/usr/bin/env bash
# smoke.sh — verify the virtual rack behaves like a Redfish-managed fleet:
#   1. ServiceRoot responds (authenticated)
#   2. Unauthenticated requests are rejected (basic auth is really on)
#   3. /redfish/v1/Systems lists exactly N systems
#   4. Power on + power off one system via Redfish, verified against virsh
#   5. VirtualMedia insert of a dummy ISO (xorriso) — or clean "unsupported"
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

[ -f "${STATE_DIR}/nodes" ] || die "no lab state — run up.sh first"
NODES="$(cat "${STATE_DIR}/nodes")"

PASS=0; FAIL=0; RESULTS=()
record() { # record <PASS|FAIL> <name> [detail]
  local status="$1" name="$2" detail="${3:-}"
  RESULTS+=("$(printf '%-4s %s%s' "${status}" "${name}" "${detail:+ — ${detail}}")")
  if [ "${status}" = PASS ]; then PASS=$((PASS+1)); else FAIL=$((FAIL+1)); fi
  printf '%s: %s%s\n' "${status}" "${name}" "${detail:+ — ${detail}}"
}

cleanup() {
  if [ -f "${STATE_DIR}/httpd.pid" ]; then
    kill "$(cat "${STATE_DIR}/httpd.pid")" 2>/dev/null || true
    rm -f "${STATE_DIR}/httpd.pid"
  fi
}
trap cleanup EXIT

# --- 1. ServiceRoot ----------------------------------------------------------
if ver="$(rf -f "${REDFISH}/redfish/v1/" 2>/dev/null | jq -er '.RedfishVersion')"; then
  record PASS "ServiceRoot responds" "RedfishVersion ${ver}"
else
  record FAIL "ServiceRoot responds" "GET ${REDFISH}/redfish/v1/ failed"
fi

# --- 2. auth enforced --------------------------------------------------------
code="$(curl -s -o /dev/null -w '%{http_code}' "${REDFISH}/redfish/v1/Systems" || true)"
if [ "${code}" = "401" ]; then
  record PASS "Basic auth enforced" "unauthenticated GET /Systems -> 401"
else
  record FAIL "Basic auth enforced" "unauthenticated GET /Systems -> ${code} (want 401)"
fi

# --- 3. systems count --------------------------------------------------------
systems_json="$(rf -f "${REDFISH}/redfish/v1/Systems" 2>/dev/null || echo '{}')"
count="$(jq -r '.Members | length' <<<"${systems_json}" 2>/dev/null || echo 0)"
if [ "${count}" = "${NODES}" ]; then
  record PASS "Systems collection lists N=${NODES}" "${count} member(s)"
else
  record FAIL "Systems collection lists N=${NODES}" "got ${count} member(s)"
fi

# Pick the first system for the power + vmedia checks.
sys_path="$(jq -r '.Members[0]."@odata.id" // empty' <<<"${systems_json}")"
sys_uuid="${sys_path##*/}"
sys_name="$(rf -f "${REDFISH}${sys_path}" 2>/dev/null | jq -r '.Name // empty')"

wait_domstate() { # wait_domstate <domain> <state> — poll virsh, 60s budget
  local dom="$1" want="$2"
  for _ in $(seq 1 120); do
    if [ "$("${VIRSH[@]}" domstate "${dom}" 2>/dev/null)" = "${want}" ]; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

# --- 4. power on / off via Redfish, verified in virsh ------------------------
if [ -z "${sys_path}" ] || [ -z "${sys_name}" ]; then
  record FAIL "Power on via Redfish" "no system to test against"
  record FAIL "Power off via Redfish" "no system to test against"
else
  reset_url="${REDFISH}${sys_path}/Actions/ComputerSystem.Reset"
  code="$(rf -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
    -X POST -d '{"ResetType": "On"}' "${reset_url}" || true)"
  if [[ "${code}" =~ ^2 ]] && wait_domstate "${sys_name}" running; then
    record PASS "Power on via Redfish" "${sys_name}: virsh domstate=running (POST ${code})"
  else
    record FAIL "Power on via Redfish" "${sys_name}: POST ${code}, domstate=$("${VIRSH[@]}" domstate "${sys_name}" 2>/dev/null || echo '?')"
  fi

  code="$(rf -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
    -X POST -d '{"ResetType": "ForceOff"}' "${reset_url}" || true)"
  if [[ "${code}" =~ ^2 ]] && wait_domstate "${sys_name}" "shut off"; then
    record PASS "Power off via Redfish" "${sys_name}: virsh domstate=shut off (POST ${code})"
  else
    record FAIL "Power off via Redfish" "${sys_name}: POST ${code}, domstate=$("${VIRSH[@]}" domstate "${sys_name}" 2>/dev/null || echo '?')"
  fi
fi

# --- 5. VirtualMedia insert --------------------------------------------------
if [ -z "${sys_uuid}" ]; then
  record FAIL "VirtualMedia insert" "no system to test against"
else
  # Dummy ISO + a throwaway HTTP server: sushy fetches the image over HTTP.
  iso="${STATE_DIR}/dummy.iso"
  if [ ! -f "${iso}" ]; then
    isodir="${STATE_DIR}/iso-root"
    mkdir -p "${isodir}"
    echo "prospect e2e dummy iso" > "${isodir}/README.TXT"
    xorriso -as mkisofs -quiet -o "${iso}" -V PROSPECT_E2E -r "${isodir}" 2>/dev/null
  fi
  http_port=8099
  ( cd "${STATE_DIR}" && exec python3 -m http.server "${http_port}" --bind 127.0.0.1 \
      >> "${STATE_DIR}/log/httpd.log" 2>&1 ) &
  echo $! > "${STATE_DIR}/httpd.pid"
  for _ in $(seq 1 20); do
    curl -sf -o /dev/null "http://127.0.0.1:${http_port}/dummy.iso" && break
    sleep 0.25
  done

  # Discover the CD slot the Redfish way: Manager for this System ->
  # VirtualMedia collection -> member ending in /Cd.
  vm_coll="$(rf -f "${REDFISH}/redfish/v1/Managers" 2>/dev/null \
    | jq -r '.Members[]."@odata.id"' \
    | while read -r m; do
        mgr="$(rf -f "${REDFISH}${m}" 2>/dev/null)" || continue
        if jq -e --arg sys "${sys_path}" \
             '.Links.ManagerForServers[]?."@odata.id" == $sys' <<<"${mgr}" >/dev/null; then
          jq -r '.VirtualMedia."@odata.id" // empty' <<<"${mgr}"
          break
        fi
      done)"
  cd_path="$(rf -f "${REDFISH}${vm_coll}" 2>/dev/null \
    | jq -r '.Members[]."@odata.id" | select(endswith("/Cd"))' | head -1)"
  vm_url="${REDFISH}${cd_path}"
  body="$(mktemp -p "${STATE_DIR}")"
  code=000
  if [ -n "${cd_path}" ]; then
    code="$(rf -o "${body}" -w '%{http_code}' -H 'Content-Type: application/json' \
      -X POST -d "{\"Image\": \"http://127.0.0.1:${http_port}/dummy.iso\"}" \
      "${vm_url}/Actions/VirtualMedia.InsertMedia" || true)"
  else
    echo "no CD VirtualMedia slot found via Managers" > "${body}"
  fi
  if [[ "${code}" =~ ^2 ]]; then
    inserted="$(rf -f "${vm_url}" 2>/dev/null | jq -r '.Inserted')"
    record PASS "VirtualMedia insert" "POST ${code}, Inserted=${inserted}"
    rf -o /dev/null -H 'Content-Type: application/json' -X POST -d '{}' \
      "${vm_url}/Actions/VirtualMedia.EjectMedia" 2>/dev/null || true
  elif grep -qi "not supported\|unsupported" "${body}" 2>/dev/null; then
    record PASS "VirtualMedia insert" "reported unsupported by sushy (HTTP ${code})"
  else
    record FAIL "VirtualMedia insert" "HTTP ${code}: $(head -c 200 "${body}" | tr '\n' ' ')"
  fi
  rm -f "${body}"
fi

# --- summary -----------------------------------------------------------------
echo
echo "=== smoke summary ==="
for r in "${RESULTS[@]}"; do echo "  ${r}"; done
echo "  ---"
echo "  ${PASS} passed, ${FAIL} failed"
[ "${FAIL}" -eq 0 ] && echo "  RESULT: PASS" || { echo "  RESULT: FAIL"; exit 1; }
