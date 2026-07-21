#!/usr/bin/env bash
# fleet-e2e.sh — the money demo: the whole Phase 3 control loop, end to end,
# driven entirely by the server. NO per-host triggers — one discovery scan is
# the only operator action against the fleet; the reconciler + action engine do
# everything else (docs/02-architecture.md §2/§4, docs/03-roadmap.md Phase 3).
#
#   up.sh 2                 two UEFI/OVMF nodes + sushy Redfish BMC
#   redefine each node      1 GiB RAM, serial -> file, on_reboot=destroy (the
#                           measured sushy quirk — see provision-e2e.sh REBOOT
#                           NOTE; the action engine drives the eject/boot/power
#                           choreography this lab requires)
#   build-image.sh          minimal UEFI-bootable raw OS image, zstd + sha256
#   http.server             serves that image where guests reach it (10.0.2.2)
#   postgres.sh start       throwaway Postgres, reset to a clean db
#   prospectd --mode=all    real server: reconciler (short interval) + action
#                           engine (2 workers), auth DISABLED (lab), external
#                           /local URLs pointed at itself so guests + BMCs reach
#                           the boot assets and report endpoints it serves
#   POST /api/v1/scans      the ONE trigger: discover the rack over Redfish
#   ...then hands off to the reconciler:
#     (a) auto-inspect      both discovered hosts boot the inspection ramdisk;
#                           manifests land -> state "inspected", labels derived
#                           (vendor/arch/model) from the facts
#     operator config       create ONE profile (the OS image) + ONE placement
#                           rule keyed on the vendor label the fleet actually
#                           reported — fleet-wide config, still zero per-host
#     (b) placement         rule matches both hosts -> desired_profile_id stamped
#     (c) provision         both hosts imaged, seeded, rebooted to disk, marked
#                           "provisioned" — in parallel, by the two workers
#   assert                  both provisioned by the reconciler, every action
#                           created_by=reconciler, then idempotency: another few
#                           ticks enqueue NOTHING and nothing regresses
#
# This is slow: two nodes each boot a TCG ramdisk twice (inspect, then
# provision). Budget tens of minutes; every wait is env-overridable below.
# Idempotent, non-interactive, honest exit code; tears everything down on exit.
# Run inside the nix devShell:  nix develop --command hack/e2e/fleet-e2e.sh
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

DEV_DIR="$(cd "${E2E_DIR}/../dev" && pwd)"
RAMDISK_DIR="$(cd "${E2E_DIR}/../../ramdisk" && pwd)"
REPO_ROOT="$(cd "${E2E_DIR}/../.." && pwd)"

NODES=2
GUEST_MEM_KIB="${PROSPECT_FLEET_MEM_KIB:-1048576}"          # 1 GiB per node
RECONCILE_INTERVAL="${PROSPECT_FLEET_RECONCILE:-8s}"
INSPECT_TIMEOUT="${PROSPECT_FLEET_INSPECT_TIMEOUT:-720}"    # s: scan -> both inspected
PROVISION_TIMEOUT="${PROSPECT_FLEET_PROVISION_TIMEOUT:-1200}" # s: rule -> both provisioned
SCAN_TIMEOUT="${PROSPECT_FLEET_SCAN_TIMEOUT:-60}"           # s: scan completes

PGPORT=5433
PGDATABASE=prospect
DB_URL="postgres://127.0.0.1:${PGPORT}/${PGDATABASE}?sslmode=disable"

PROSPECTD_DIR=""; PROSPECTD_PID=""; PROSPECTD_LOG=""; BASE=""
IMGHTTP_PID=""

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
    kill "${PROSPECTD_PID}" 2>/dev/null; wait "${PROSPECTD_PID}" 2>/dev/null
    log "stopped prospectd (pid ${PROSPECTD_PID})"
  fi
  [ -n "${IMGHTTP_PID}" ] && kill "${IMGHTTP_PID}" 2>/dev/null
  "${DEV_DIR}/postgres.sh" stop >/dev/null 2>&1 && log "stopped postgres"
  "${E2E_DIR}/down.sh" --quiet >/dev/null 2>&1
  log "lab torn down"
}
trap cleanup EXIT

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

api() { curl -sS "$@"; } # auth disabled: no bearer needed

# --- 0. lab: two nodes, each redefined for a ramdisk boot --------------------
log "bringing up virtual rack (${NODES} nodes)"
"${E2E_DIR}/up.sh" "${NODES}" >/dev/null 2>&1 || die "lab up failed (run hack/e2e/up.sh ${NODES} to see why)"
PROSPECTD_DIR="${STATE_DIR}/prospectd"
PROSPECTD_LOG="${PROSPECTD_DIR}/prospectd.log"
mkdir -p "${PROSPECTD_DIR}"

redefine_node() { # redefine_node <name>
  local node="$1" console="${STATE_DIR}/console-$1.log"
  "${VIRSH[@]}" dumpxml "${node}" > "${STATE_DIR}/${node}-orig.xml"
  python3 - "${GUEST_MEM_KIB}" "${console}" "${STATE_DIR}/${node}-orig.xml" > "${STATE_DIR}/${node}.xml" <<'PY'
import sys, xml.etree.ElementTree as ET
mem_kib, console_log, xml_path = sys.argv[1], sys.argv[2], sys.argv[3]
root = ET.parse(xml_path).getroot()
for tag in ("memory", "currentMemory"):
    e = root.find(tag)
    if e is None:
        e = ET.SubElement(root, tag)
    e.set("unit", "KiB"); e.text = mem_kib
# on_reboot=destroy: the agent's post-success reboot parks the domain off so the
# action engine can flip boot config before powering it back on (sushy quirk).
e = root.find("on_reboot")
if e is None:
    e = ET.SubElement(root, "on_reboot")
e.text = "destroy"
devices = root.find("devices")
for tag in ("serial", "console"):
    for e in devices.findall(tag):
        devices.remove(e)
s = ET.SubElement(devices, "serial", {"type": "file"})
ET.SubElement(s, "source", {"path": console_log, "append": "on"})
ET.SubElement(s, "target", {"port": "0"})
c = ET.SubElement(devices, "console", {"type": "file"})
ET.SubElement(c, "source", {"path": console_log, "append": "on"})
ET.SubElement(c, "target", {"type": "serial", "port": "0"})
sys.stdout.write(ET.tostring(root, encoding="unicode"))
PY
  "${VIRSH[@]}" define "${STATE_DIR}/${node}.xml" >/dev/null || die "redefine ${node} failed"
}
mapfile -t LAB_NODES < <(lab_domains)
[ "${#LAB_NODES[@]}" -eq "${NODES}" ] || die "expected ${NODES} lab nodes, found ${#LAB_NODES[@]}"
for n in "${LAB_NODES[@]}"; do
  log "redefining ${n}: mem=${GUEST_MEM_KIB}KiB, serial->file, on_reboot=destroy"
  redefine_node "${n}"
done

# --- build the bootable test image + serve it where guests can reach it ------
log "building UEFI test image (ramdisk/build-image.sh)"
mkdir -p "${STATE_DIR}/log"
"${RAMDISK_DIR}/build-image.sh" "${STATE_DIR}/image" >> "${STATE_DIR}/log/build-image.log" 2>&1 \
  || die "build-image.sh failed (see ${STATE_DIR}/log/build-image.log)"
IMAGE_SHA="$(cat "${STATE_DIR}/image/prospect-testimg.sha256")"
IMG_PORT="$(free_port)"
( cd "${STATE_DIR}/image" && exec python3 -m http.server "${IMG_PORT}" --bind 127.0.0.1 \
    >> "${STATE_DIR}/log/image-http.log" 2>&1 ) &
IMGHTTP_PID=$!
IMAGE_URL="http://10.0.2.2:${IMG_PORT}/prospect-testimg.raw.zst"   # 10.0.2.2 = host as the guest sees it
for _ in $(seq 1 20); do
  curl -sf -o /dev/null "http://127.0.0.1:${IMG_PORT}/prospect-testimg.raw.zst" && break; sleep 0.25
done
log "serving OS image at ${IMAGE_URL} (uncompressed sha256=${IMAGE_SHA})"

# --- postgres (clean) + prospectd (reconciler + engine) ----------------------
log "starting postgres"
"${DEV_DIR}/postgres.sh" start >/dev/null 2>&1 || die "postgres start failed"
log "resetting database ${PGDATABASE}"
psql -h 127.0.0.1 -p "${PGPORT}" -d postgres -v ON_ERROR_STOP=1 \
  -c "DROP DATABASE IF EXISTS ${PGDATABASE} WITH (FORCE);" >/dev/null || die "dropping db failed"
createdb -h 127.0.0.1 -p "${PGPORT}" "${PGDATABASE}" || die "creating db failed"

log "building prospectd"
( cd "${REPO_ROOT}" && GOTOOLCHAIN=local go build -o "${PROSPECTD_DIR}/prospectd" ./cmd/prospectd ) \
  || die "prospectd build failed"

PORT="$(free_port)"
BASE="http://127.0.0.1:${PORT}"
# external-url: what provisioning/inspection GUESTS use (boot assets + report
# endpoints prospectd serves). local-url: what the BMC (sushy, a host process)
# fetches ISOs from. Both point at prospectd's own listener.
log "starting prospectd on ${BASE} (--mode=all, auth DISABLED, reconciler+engine on)"
PROSPECT_DB_URL="${DB_URL}" \
  "${PROSPECTD_DIR}/prospectd" \
  --mode=all --listen "127.0.0.1:${PORT}" --log-level info --auth=disabled \
  --reconcile-interval "${RECONCILE_INTERVAL}" --action-workers 2 \
  --bmc-user "${BMC_USER}" --bmc-pass "${BMC_PASS}" \
  --external-url "http://10.0.2.2:${PORT}" --local-url "${BASE}" \
  --ramdisk-build-script "${RAMDISK_DIR}/build-iso.sh" \
  --action-work-dir "${STATE_DIR}/actions" \
  --inspect-timeout 12m --provision-timeout 15m \
  >"${PROSPECTD_LOG}" 2>&1 &
PROSPECTD_PID=$!
for _ in $(seq 1 60); do
  curl -sf -o /dev/null "${BASE}/healthz" 2>/dev/null && break
  kill -0 "${PROSPECTD_PID}" 2>/dev/null || die "prospectd exited early (see ${PROSPECTD_LOG})"
  sleep 0.25
done
curl -sf -o /dev/null "${BASE}/healthz" 2>/dev/null || die "prospectd not answering (see ${PROSPECTD_LOG})"
log "prospectd healthy (pid ${PROSPECTD_PID})"

# --- helpers -----------------------------------------------------------------
host_ids()    { api "${BASE}/api/v1/hosts" | jq -r '.[].id'; }
host_field()  { api "${BASE}/api/v1/hosts/$1" | jq -r "$2"; } # host_field <id> <jq>
host_actions(){ api "${BASE}/api/v1/hosts/$1/actions"; }
# count hosts (across the fleet) satisfying a jq boolean over each host object.
# The select expression is the LAST argument; any earlier args (e.g.
# --arg p <id>) are passed straight through to jq.
count_hosts_where() {
  local expr="${!#}"
  local jqargs=("${@:1:$#-1}")
  api "${BASE}/api/v1/hosts" | jq "${jqargs[@]}" "[.[] | select(${expr})] | length"
}

poll() { # poll <timeout_s> <label> <cmd...>; succeeds when cmd exits 0
  local budget="$1" label="$2"; shift 2
  local i
  for ((i=0; i<budget; i++)); do
    "$@" && return 0
    sleep 1
  done
  log "timeout after ${budget}s waiting for: ${label}"
  return 1
}

# --- 1. the ONE trigger: discover the rack -----------------------------------
TARGET="${REDFISH#http://}"
scan_body="{\"targets\":[\"${TARGET}\"],\"credentials\":[{\"username\":\"${BMC_USER}\",\"password\":\"${BMC_PASS}\"}]}"
log "POST /api/v1/scans — the only fleet trigger in this demo"
scan_id="$(api -X POST "${BASE}/api/v1/scans" -H 'Content-Type: application/json' -d "${scan_body}" | jq -r '.id')"
[ -n "${scan_id}" ] && [ "${scan_id}" != null ] || die "scan POST returned no id"
scan_done() { [ "$(api "${BASE}/api/v1/scans/${scan_id}" | jq -r '.status // "?"')" = completed ]; }
poll "${SCAN_TIMEOUT}" "scan ${scan_id:0:8} completes" scan_done || die "scan did not complete"

count="$(api "${BASE}/api/v1/hosts" | jq 'length')"
[ "${count}" = "${NODES}" ] \
  && record PASS "Rack discovered" "${count} hosts from one scan" \
  || { record FAIL "Rack discovered" "got ${count}, want ${NODES}"; }
mapfile -t HOSTS < <(host_ids)

# --- 2. reconciler auto-inspects both hosts (zero-touch) ---------------------
all_inspected() { [ "$(count_hosts_where '.inspected_at != null')" = "${NODES}" ]; }
log "waiting up to ${INSPECT_TIMEOUT}s for the reconciler to auto-inspect both hosts"
if poll "${INSPECT_TIMEOUT}" "both hosts inspected" all_inspected; then
  record PASS "Reconciler auto-inspected the fleet" "${NODES}/${NODES} hosts have manifests"
else
  record FAIL "Reconciler auto-inspected the fleet" "$(count_hosts_where '.inspected_at != null')/${NODES} inspected"
fi

# every inspect action must be reconciler-driven and have succeeded. The host's
# inspected_at flips (manifest ingestion) a beat before the engine finalizes the
# action row, so poll for the action to reach a terminal succeeded state rather
# than sampling the instant all_inspected returned.
succeeded_inspects() {
  local ok=0 h n
  for h in "${HOSTS[@]}"; do
    n="$(host_actions "${h}" | jq '[.[] | select(.type=="inspect" and .created_by=="reconciler" and .status=="succeeded")] | length')"
    [ "${n:-0}" -ge 1 ] 2>/dev/null && ok=$((ok+1))
  done
  echo "${ok}"
}
inspects_ok() { [ "$(succeeded_inspects)" = "${NODES}" ]; }
if poll 180 "inspect actions reach succeeded" inspects_ok; then
  record PASS "Inspect actions are reconciler-driven" "${NODES}/${NODES} hosts, created_by=reconciler, succeeded"
else
  record FAIL "Inspect actions are reconciler-driven" "only $(succeeded_inspects)/${NODES} have a succeeded reconciler inspect"
fi

# labels derived from the in-band facts
labelled="$(count_hosts_where '(.labels.vendor // "") != "" and (.labels.arch // "") != ""')"
[ "${labelled}" = "${NODES}" ] \
  && record PASS "Labels derived from facts" "vendor+arch on ${labelled}/${NODES} hosts" \
  || record FAIL "Labels derived from facts" "only ${labelled}/${NODES} carry vendor+arch labels"

# --- 3. operator config: one profile + one placement rule (fleet-wide) -------
VENDOR="$(host_field "${HOSTS[0]}" '.labels.vendor // empty')"
if [ -n "${VENDOR}" ]; then
  SELECTOR="labels[\"vendor\"] == \"${VENDOR}\""
else
  SELECTOR="facts.memory.total_bytes > 0"   # fallback: still fleet-wide
fi
log "creating profile + placement rule (selector: ${SELECTOR})"
PROFILE_ID="$(api -X POST "${BASE}/api/v1/profiles" -H 'Content-Type: application/json' -d "$(jq -n \
  --arg url "${IMAGE_URL}" --arg sha "${IMAGE_SHA}" \
  '{name:"fleet-os", image_url:$url, image_sha256:$sha, seed_user_data:"#cloud-config\nhostname: prospect-fleet\n", description:"fleet-e2e money demo"}')" \
  | jq -r '.id')"
[ -n "${PROFILE_ID}" ] && [ "${PROFILE_ID}" != null ] || die "profile create failed: $(api "${BASE}/api/v1/profiles")"
RULE_ID="$(api -X POST "${BASE}/api/v1/rules" -H 'Content-Type: application/json' -d "$(jq -n \
  --arg sel "${SELECTOR}" --arg pid "${PROFILE_ID}" \
  '{name:"fleet-placement", priority:10, selector:$sel, profile_id:$pid}')" \
  | jq -r '.id')"
[ -n "${RULE_ID}" ] && [ "${RULE_ID}" != null ] || die "rule create failed: $(api "${BASE}/api/v1/rules")"
record PASS "Profile + placement rule created" "profile ${PROFILE_ID:0:8}, rule ${RULE_ID:0:8}"

# --- 4. reconciler places + provisions the whole fleet -----------------------
all_desired() { [ "$(count_hosts_where --arg p "${PROFILE_ID}" '.desired_profile_id == $p')" = "${NODES}" ]; }
if poll 60 "rule stamps desired profile on both hosts" all_desired; then
  record PASS "Rule matched: desired profile stamped" "${NODES}/${NODES} hosts -> fleet-os"
else
  record FAIL "Rule matched: desired profile stamped" "$(count_hosts_where --arg p "${PROFILE_ID}" '.desired_profile_id == $p')/${NODES} stamped"
fi

all_provisioned() { [ "$(count_hosts_where --arg p "${PROFILE_ID}" '.state == "provisioned" and .provisioned_profile_id == $p')" = "${NODES}" ]; }
log "waiting up to ${PROVISION_TIMEOUT}s for the engine to provision both hosts"
if poll "${PROVISION_TIMEOUT}" "both hosts provisioned" all_provisioned; then
  record PASS "Fleet provisioned by the reconciler" "${NODES}/${NODES} hosts state=provisioned, on the right profile"
else
  prov="$(count_hosts_where '.state == "provisioned"')"
  failed="$(count_hosts_where '.state == "failed"')"
  record FAIL "Fleet provisioned by the reconciler" "provisioned=${prov} failed=${failed} of ${NODES} (see ${PROSPECTD_LOG})"
fi

prov_ok=0
for h in "${HOSTS[@]}"; do
  n="$(host_actions "${h}" | jq '[.[] | select(.type=="provision" and .created_by=="reconciler" and .status=="succeeded")] | length')"
  [ "${n:-0}" -ge 1 ] 2>/dev/null && prov_ok=$((prov_ok+1))
done
[ "${prov_ok}" = "${NODES}" ] \
  && record PASS "Provision actions are reconciler-driven" "${prov_ok}/${NODES} hosts, created_by=reconciler, succeeded" \
  || record FAIL "Provision actions are reconciler-driven" "only ${prov_ok}/${NODES} have a succeeded reconciler provision"

# zero manual triggers: NOTHING the engine ran was operator-created
operator_actions="$(api "${BASE}/api/v1/actions?limit=100" | jq '[.[] | select(.created_by != "reconciler")] | length' 2>/dev/null || echo '?')"
[ "${operator_actions}" = "0" ] \
  && record PASS "Zero manual per-host triggers" "every action created_by=reconciler" \
  || record FAIL "Zero manual per-host triggers" "${operator_actions} operator-created action(s) found"

no_failed="$(count_hosts_where '.state == "failed" or .state == "ambiguous"')"
[ "${no_failed}" = "0" ] \
  && record PASS "No host failed or parked ambiguous" "0 hosts in failed/ambiguous" \
  || record FAIL "No host failed or parked ambiguous" "${no_failed} host(s) in failed/ambiguous"

# --- 5. idempotency: more ticks change nothing -------------------------------
before="$(api "${BASE}/api/v1/actions?limit=100" | jq 'length')"
log "idempotency: letting the reconciler tick a few more times (no work should be enqueued)"
sleep 30   # several reconcile intervals at ${RECONCILE_INTERVAL}
after="$(api "${BASE}/api/v1/actions?limit=100" | jq 'length')"
still_prov="$(count_hosts_where --arg p "${PROFILE_ID}" '.state == "provisioned" and .provisioned_profile_id == $p')"
if [ "${before}" = "${after}" ] && [ "${still_prov}" = "${NODES}" ]; then
  record PASS "Reconciler is idempotent at steady state" "action count stable at ${after}, ${NODES}/${NODES} still provisioned"
else
  record FAIL "Reconciler is idempotent at steady state" "actions ${before}->${after}, provisioned ${still_prov}/${NODES}"
fi

# --- summary -----------------------------------------------------------------
echo
echo "=== fleet-e2e summary ==="
for r in "${RESULTS[@]}"; do echo "  ${r}"; done
echo "  ---"
echo "  ${PASS} passed, ${FAIL} failed"
if [ "${FAIL}" -ne 0 ]; then
  echo "  --- host states ---"
  api "${BASE}/api/v1/hosts" | jq -c '.[] | {id: .id[0:8], state, vendor: .labels.vendor, desired: .desired_profile_id, provisioned: .provisioned_profile_id}' 2>/dev/null | sed 's/^/  /'
  echo "  --- prospectd log (tail) ---"
  tail -n 40 "${PROSPECTD_LOG}" 2>/dev/null | sed 's/^/  /'
  echo "  RESULT: FAIL"
  exit 1
fi
echo "  RESULT: PASS"
