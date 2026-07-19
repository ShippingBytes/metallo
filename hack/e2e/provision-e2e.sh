#!/usr/bin/env bash
# provision-e2e.sh — end-to-end proof of the Phase 3 provisioning ramdisk
# against the virtual rack, stub-based like inspect-e2e.sh was for Phase 2
# (the server-side reconciler/action engine is a later wave; provision_stub.py
# stands in for it and records the contract traffic).
#
#   up.sh 1                 one UEFI/OVMF node + sushy Redfish BMC
#   redefine the node       1 GiB RAM, serial console -> file, and
#                           on_reboot=destroy (see REBOOT NOTE below)
#   build-image.sh          minimal UEFI-bootable raw OS image (GRUB-EFI ESP +
#                           kernel + seedboot cloud-init shim), zstd + sha256
#   seed tar                NoCloud user-data/meta-data: hostname + a runcmd
#                           that curls the stub's /marker on first boot
#   provision_stub.py       serves image+seed, records status POSTs (JSONL)
#                           and the first-boot marker
#   build-iso.sh            provisioning ISO: same agent, cmdline gets
#                           prospect.mode=provision + image/sha/seed/report
#   prospectd inspect       (no --wait) insert vmedia, one-shot Cd, power on —
#                           the trigger is mode-agnostic BMC choreography
#   phase A                 agent images the disk, verifies sha256, appends
#                           CIDATA, POSTs start→steps→success, reboots
#   flip + power on         eject vmedia, boot override Hdd, power on (the
#                           script plays the future action engine — REBOOT NOTE)
#   phase B                 guest boots FROM DISK, seedboot applies the seed:
#                           hostname set + marker GET hits the stub
#   assert                  status sequence, sha verified, target disk,
#                           domain running from disk, boot config off cd,
#                           marker carries the seeded hostname
#
# REBOOT NOTE (measured quirk, recorded in docs/notes/provisioning-contract.md):
# sushy-tools 2.2.0 ignores BootSourceOverrideEnabled=Once and applies boot
# and media changes only to the *persistent* libvirt XML — an in-place guest
# reboot keeps the live cd-first config and would boot the ISO again. The lab
# therefore defines the node with on_reboot=destroy: the agent's reboot parks
# the domain off, and this script performs the eject → boot=disk → power-on
# sequence the real action engine will drive on such BMCs. The agent's
# prospect.reboot_delay exists for BMCs where the flip can happen in-flight.
#
# Idempotent, non-interactive, honest exit code; tears everything down on exit.
# Run inside the nix devShell:  nix develop --command hack/e2e/provision-e2e.sh
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

RAMDISK_DIR="$(cd "${E2E_DIR}/../../ramdisk" && pwd)"
REPO_ROOT="$(cd "${E2E_DIR}/../.." && pwd)"

NODE="${NODE_PREFIX}-1"
GUEST_MEM_KIB="${PROSPECT_PROVISION_MEM_KIB:-1048576}"    # 1 GiB
PROVISION_TIMEOUT="${PROSPECT_PROVISION_TIMEOUT:-420}"    # s: trigger -> agent done (phase A)
FIRSTBOOT_TIMEOUT="${PROSPECT_FIRSTBOOT_TIMEOUT:-300}"    # s: power on -> marker (phase B)
SEED_HOSTNAME="prospect-e2e-host"

STUB_PID=""; ISOHTTP_PID=""

PASS=0; FAIL=0; RESULTS=()
record() { # record <PASS|FAIL> <name> [detail]
  local status="$1" name="$2" detail="${3:-}"
  RESULTS+=("$(printf '%-4s %s%s' "${status}" "${name}" "${detail:+ — ${detail}}")")
  if [ "${status}" = PASS ]; then PASS=$((PASS+1)); else FAIL=$((FAIL+1)); fi
  printf '%s: %s%s\n' "${status}" "${name}" "${detail:+ — ${detail}}"
}

cleanup() {
  set +e
  [ -n "${STUB_PID}" ] && kill "${STUB_PID}" 2>/dev/null
  [ -n "${ISOHTTP_PID}" ] && kill "${ISOHTTP_PID}" 2>/dev/null
  "${E2E_DIR}/down.sh" --quiet >/dev/null 2>&1
  log "lab torn down"
}
trap cleanup EXIT

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

# --- setup: lab (1 node) -----------------------------------------------------
log "bringing up virtual rack (1 node)"
"${E2E_DIR}/up.sh" 1 >/dev/null 2>&1 || die "lab up failed (run hack/e2e/up.sh 1 to see why)"

CONSOLE_LOG="${STATE_DIR}/console-${NODE}.log"
ISO="${STATE_DIR}/prospect-provision.iso"
STATUS_LOG="${STATE_DIR}/provision-status.jsonl"
MARKER_LOG="${STATE_DIR}/provision-marker.log"

DOM_UUID="$("${VIRSH[@]}" domuuid "${NODE}" 2>/dev/null)" || die "cannot read domuuid for ${NODE}"
DOM_UUID="$(tr '[:upper:]' '[:lower:]' <<<"${DOM_UUID}" | tr -d '[:space:]')"
log "node ${NODE} uuid=${DOM_UUID}"

# --- redefine the node: RAM + file serial + on_reboot=destroy ----------------
log "redefining ${NODE}: mem=${GUEST_MEM_KIB}KiB, serial->file, on_reboot=destroy"
"${VIRSH[@]}" dumpxml "${NODE}" > "${STATE_DIR}/${NODE}-orig.xml"
python3 - "${GUEST_MEM_KIB}" "${CONSOLE_LOG}" "${STATE_DIR}/${NODE}-orig.xml" > "${STATE_DIR}/${NODE}.xml" <<'PY'
import sys, xml.etree.ElementTree as ET
mem_kib, console_log, xml_path = sys.argv[1], sys.argv[2], sys.argv[3]
tree = ET.parse(xml_path)
root = tree.getroot()
for tag in ("memory", "currentMemory"):
    e = root.find(tag)
    if e is None:
        e = ET.SubElement(root, tag)
    e.set("unit", "KiB")
    e.text = mem_kib
# on_reboot destroy: the agent's reboot parks the domain off so the scripted
# "action engine" can flip boot config before the next power-on (REBOOT NOTE).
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
"${VIRSH[@]}" define "${STATE_DIR}/${NODE}.xml" >/dev/null || die "redefine ${NODE} failed"

# --- build the bootable test image -------------------------------------------
log "building UEFI test image (ramdisk/build-image.sh)"
"${RAMDISK_DIR}/build-image.sh" "${STATE_DIR}/image" >> "${STATE_DIR}/log/build-image.log" 2>&1 \
  || die "build-image.sh failed (see ${STATE_DIR}/log/build-image.log)"
IMAGE_ZST="${STATE_DIR}/image/prospect-testimg.raw.zst"
IMAGE_SHA="$(cat "${STATE_DIR}/image/prospect-testimg.sha256")"
log "image: ${IMAGE_ZST} ($(du -h "${IMAGE_ZST}" | cut -f1)), uncompressed sha256=${IMAGE_SHA}"

# --- provision stub (image + seed + status + marker) -------------------------
STUB_PORT="$(free_port)"
SERVER_URL="http://10.0.2.2:${STUB_PORT}"   # host as the guest sees it (slirp)

# NoCloud seed tar: hostname + first-boot marker curl to the stub.
SEED_DIR="${STATE_DIR}/seed"
mkdir -p "${SEED_DIR}"
cat > "${SEED_DIR}/user-data" <<EOF
#cloud-config
hostname: ${SEED_HOSTNAME}
runcmd:
  - curl -sf "${SERVER_URL}/marker?host=${SEED_HOSTNAME}&src=runcmd"
EOF
cat > "${SEED_DIR}/meta-data" <<EOF
instance-id: iid-${NODE}
local-hostname: ${SEED_HOSTNAME}
EOF
tar -cf "${STATE_DIR}/seed.tar" -C "${SEED_DIR}" user-data meta-data
log "seed tar built (hostname=${SEED_HOSTNAME}, marker -> ${SERVER_URL}/marker)"

python3 "${E2E_DIR}/provision_stub.py" --host 127.0.0.1 --port "${STUB_PORT}" \
  --image "${IMAGE_ZST}" --seed "${STATE_DIR}/seed.tar" \
  --status-log "${STATUS_LOG}" --marker-log "${MARKER_LOG}" \
  >> "${STATE_DIR}/log/provision-stub.log" 2>&1 &
STUB_PID=$!
sleep 1
kill -0 "${STUB_PID}" 2>/dev/null || die "provision stub died (see ${STATE_DIR}/log/provision-stub.log)"
log "provision stub on 127.0.0.1:${STUB_PORT} (guest sees ${SERVER_URL})"

# --- token + provisioning ISO ------------------------------------------------
PROV_TOKEN="e2e-$(head -c16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
log "minted provisioning token (${#PROV_TOKEN} chars) for X-Prospect-Token"

log "building provisioning ISO (mode=provision, report=/provision-status)"
PROSPECT_CMDLINE_EXTRA="prospect.mode=provision prospect.image=${SERVER_URL}/image.raw.zst prospect.image_sha256=${IMAGE_SHA} prospect.seed=${SERVER_URL}/seed.tar prospect.report=/provision-status prospect.reboot_delay=3" \
  "${RAMDISK_DIR}/build-iso.sh" "${SERVER_URL}" "${ISO}" "${PROV_TOKEN}" \
  >> "${STATE_DIR}/log/build-iso.log" 2>&1 \
  || die "build-iso.sh failed (see ${STATE_DIR}/log/build-iso.log)"
log "ISO built: ${ISO} ($(du -h "${ISO}" | cut -f1))"

# --- serve the ISO over HTTP for sushy to fetch ------------------------------
ISO_PORT="$(free_port)"
( cd "${STATE_DIR}" && exec python3 -m http.server "${ISO_PORT}" --bind 127.0.0.1 \
    >> "${STATE_DIR}/log/iso-http.log" 2>&1 ) &
ISOHTTP_PID=$!
for _ in $(seq 1 20); do
  curl -sf -o /dev/null "http://127.0.0.1:${ISO_PORT}/$(basename "${ISO}")" && break
  sleep 0.25
done
ISO_URL="http://127.0.0.1:${ISO_PORT}/$(basename "${ISO}")"
log "serving ISO at ${ISO_URL}"

# --- build prospectd + trigger the provisioning boot -------------------------
log "building prospectd"
( cd "${REPO_ROOT}" && GOTOOLCHAIN=local go build -o "${STATE_DIR}/prospectd" ./cmd/prospectd ) \
  || die "prospectd build failed"

# The trigger (insert vmedia, one-shot Cd override, power on) is identical for
# inspection and provisioning — reuse `prospectd inspect` WITHOUT --wait (its
# wait semantics are poweroff-shaped; we watch status reports instead).
log "prospectd inspect (trigger only, no --wait): vmedia insert + Cd once + power on"
set +e
"${STATE_DIR}/prospectd" inspect \
  --endpoint "${SUSHY_IP}:${SUSHY_PORT}" --scheme http \
  --cred "${BMC_USER}:${BMC_PASS}" \
  --system "${DOM_UUID}" --iso-url "${ISO_URL}" 2>&1 | sed 's/^/    trigger| /'
trigger_rc=${PIPESTATUS[0]}
set -e
[ "${trigger_rc}" -eq 0 ] || die "provisioning trigger failed rc=${trigger_rc}"

# --- phase A: wait for the agent's terminal status report --------------------
terminal_phase() { # last terminal phase in the status log, if any
  jq -rs 'map(select(.phase == "success" or .phase == "failure")) | last | .phase // empty' \
    "${STATUS_LOG}" 2>/dev/null
}
log "waiting up to ${PROVISION_TIMEOUT}s for the agent's success/failure report"
phaseA=""
for _ in $(seq 1 "${PROVISION_TIMEOUT}"); do
  phaseA="$(terminal_phase)"
  [ -n "${phaseA}" ] && break
  sleep 1
done
log "terminal report: ${phaseA:-none} (status log: $(wc -l < "${STATUS_LOG}" 2>/dev/null || echo 0) report(s))"

# The agent reboots after success; on_reboot=destroy parks the domain off.
if [ "${phaseA}" = "success" ]; then
  log "waiting for the agent's reboot to park the domain (on_reboot=destroy)"
  for _ in $(seq 1 60); do
    [ "$("${VIRSH[@]}" domstate "${NODE}" 2>/dev/null)" = "shut off" ] && break
    sleep 1
  done
fi

# --- assertions on the status-report sequence --------------------------------
jqs() { jq -rs "$1" "${STATUS_LOG}" 2>/dev/null; }

if [ "${phaseA}" = "success" ]; then
  record PASS "Agent reported terminal success" "$(jqs 'length') report(s)"
else
  record FAIL "Agent reported terminal success" "terminal phase: ${phaseA:-none} (see ${CONSOLE_LOG})"
fi

if [ -s "${STATUS_LOG}" ]; then
  first="$(jqs 'first | .phase')"
  [ "${first}" = "start" ] && record PASS "First report is phase=start" \
    || record FAIL "First report is phase=start" "got ${first}"

  steps="$(jqs 'map(select(.phase=="step") | .step) | join(",")')"
  want_steps=(select-disk write-image verify-sha256 partprobe seed-cidata)
  missing=""
  for s in "${want_steps[@]}"; do
    grep -q "${s}" <<<"${steps}" || missing="${missing} ${s}"
  done
  [ -z "${missing}" ] && record PASS "All step reports present" "${steps}" \
    || record FAIL "All step reports present" "missing:${missing} (got: ${steps})"

  rep_sha="$(jqs 'map(select(.phase=="success")) | last | .image_sha256 // empty')"
  [ "${rep_sha}" = "${IMAGE_SHA}" ] && record PASS "sha256 verified by agent" "${rep_sha}" \
    || record FAIL "sha256 verified by agent" "reported=${rep_sha} want=${IMAGE_SHA}"

  disk="$(jqs 'map(select(.target_disk != null and .target_disk != "")) | last | .target_disk // empty')"
  [ "${disk}" = "/dev/sda" ] && record PASS "Deterministic target disk" "${disk}" \
    || record FAIL "Deterministic target disk" "got ${disk} (want /dev/sda)"

  sys="$(jqs 'first | .system_uuid // empty' | tr '[:upper:]' '[:lower:]')"
  [ "${sys}" = "${DOM_UUID}" ] && record PASS "Reports carry the system UUID" "${sys}" \
    || record FAIL "Reports carry the system UUID" "reported=${sys} domain=${DOM_UUID}"

  if grep -q "status:" "${STATE_DIR}/log/provision-stub.log" 2>/dev/null \
     && ! grep -q "rejected status" "${STATE_DIR}/log/provision-stub.log"; then
    record PASS "Status POSTs authenticated" "X-Prospect-Token accepted on all reports"
  else
    record FAIL "Status POSTs authenticated" "stub rejected at least one report"
  fi
fi

# Abort phase B only if the image never landed.
if [ "${phaseA}" != "success" ]; then
  echo
  echo "=== provision-e2e summary (aborted before boot-to-disk) ==="
  for r in "${RESULTS[@]}"; do echo "  ${r}"; done
  echo "  ---"
  echo "  ${PASS} passed, ${FAIL} failed"
  echo "  --- guest console (tail) ---"
  tail -n 40 "${CONSOLE_LOG}" 2>/dev/null | tr -d '\000' | sed 's/^/  /'
  echo "  RESULT: FAIL"
  exit 1
fi

# --- play the action engine: eject media, boot=disk, power on (REBOOT NOTE) --
log "ejecting virtual media + setting boot override Hdd (script as action engine)"
SYS_PATH="/redfish/v1/Systems/${DOM_UUID}"
# CD slot discovery via the managing Manager, as smoke.sh does.
VM_COLL="$(rf -f "${REDFISH}/redfish/v1/Managers" 2>/dev/null \
  | jq -r '.Members[]."@odata.id"' \
  | while read -r m; do
      mgr="$(rf -f "${REDFISH}${m}" 2>/dev/null)" || continue
      if jq -e --arg sys "${SYS_PATH}" \
           '.Links.ManagerForServers[]?."@odata.id" == $sys' <<<"${mgr}" >/dev/null; then
        jq -r '.VirtualMedia."@odata.id" // empty' <<<"${mgr}"
        break
      fi
    done)"
CD_PATH="$(rf -f "${REDFISH}${VM_COLL}" 2>/dev/null \
  | jq -r '.Members[]."@odata.id" | select(endswith("/Cd"))' | head -1)"
if [ -n "${CD_PATH}" ]; then
  rf -o /dev/null -H 'Content-Type: application/json' -X POST -d '{}' \
    "${REDFISH}${CD_PATH}/Actions/VirtualMedia.EjectMedia" 2>/dev/null || true
fi
# Boot override to Hdd. Mode is deliberately NOT sent (sushy would rebuild the
# OVMF loader config — internal/bmc.SetBootOverride documents the quirk).
code="$(rf -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
  -X PATCH -d '{"Boot": {"BootSourceOverrideTarget": "Hdd", "BootSourceOverrideEnabled": "Continuous"}}' \
  "${REDFISH}${SYS_PATH}" || true)"
[[ "${code}" =~ ^2 ]] || die "boot override Hdd failed (HTTP ${code})"

code="$(rf -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
  -X POST -d '{"ResetType": "On"}' "${REDFISH}${SYS_PATH}/Actions/ComputerSystem.Reset" || true)"
[[ "${code}" =~ ^2 ]] || die "power on for first boot failed (HTTP ${code})"
log "powered on — first boot from the provisioned disk"

# --- phase B: first boot from disk + cloud-init proof ------------------------
log "waiting up to ${FIRSTBOOT_TIMEOUT}s for the first-boot marker"
marker=""
for _ in $(seq 1 "${FIRSTBOOT_TIMEOUT}"); do
  marker="$(head -1 "${MARKER_LOG}" 2>/dev/null || true)"
  [ -n "${marker}" ] && break
  sleep 1
done

if [ -n "${marker}" ]; then
  record PASS "First-boot marker reached the stub" "${marker}"
else
  record FAIL "First-boot marker reached the stub" "no marker after ${FIRSTBOOT_TIMEOUT}s (see ${CONSOLE_LOG})"
fi

grep -q "host=${SEED_HOSTNAME}" <<<"${marker}" \
  && record PASS "Marker carries the seeded hostname" "host=${SEED_HOSTNAME}" \
  || record FAIL "Marker carries the seeded hostname" "marker: ${marker:-none}"

state="$("${VIRSH[@]}" domstate "${NODE}" 2>/dev/null || echo '?')"
[ "${state}" = "running" ] \
  && record PASS "Domain running from disk" "virsh domstate=${state}" \
  || record FAIL "Domain running from disk" "virsh domstate=${state}"

# Boot config really left the cd: cdrom has no per-device boot order and no
# image attached; the hd carries the boot order.
bootcfg="$("${VIRSH[@]}" dumpxml "${NODE}" 2>/dev/null | python3 -c '
import sys, xml.etree.ElementTree as ET
root = ET.fromstring(sys.stdin.read())
cd_boot = cd_src = hd_boot = False
for disk in root.iter("disk"):
    dev = disk.get("device")
    if dev == "cdrom":
        cd_boot = cd_boot or disk.find("boot") is not None
        src = disk.find("source")
        cd_src = cd_src or (src is not None and (src.get("file") or src.get("name")))
    if dev == "disk":
        hd_boot = hd_boot or disk.find("boot") is not None
print(f"cd_boot={cd_boot} cd_media={bool(cd_src)} hd_boot={hd_boot}")
')"
grep -q "cd_boot=False cd_media=False hd_boot=True" <<<"${bootcfg}" \
  && record PASS "Boot config is disk, media ejected" "${bootcfg}" \
  || record FAIL "Boot config is disk, media ejected" "${bootcfg}"

# The console log shows seedboot (from the disk image), proving which OS ran.
if grep -aq "seedboot: first-boot complete" "${CONSOLE_LOG}" 2>/dev/null; then
  record PASS "seedboot completed first boot" "console shows seed applied"
else
  record FAIL "seedboot completed first boot" "no seedboot completion in ${CONSOLE_LOG}"
fi

# --- summary -----------------------------------------------------------------
echo
echo "=== provision-e2e summary ==="
for r in "${RESULTS[@]}"; do echo "  ${r}"; done
echo "  ---"
echo "  ${PASS} passed, ${FAIL} failed"
echo "  --- recorded status-report sequence ---"
jq -c '{phase, step, target_disk, bytes_written, image_sha256, error}' "${STATUS_LOG}" 2>/dev/null | sed 's/^/  /'
if [ "${FAIL}" -ne 0 ]; then
  echo "  --- guest console (tail) ---"
  tail -n 40 "${CONSOLE_LOG}" 2>/dev/null | tr -d '\000' | sed 's/^/  /'
  echo "  RESULT: FAIL"
  exit 1
fi
echo "  RESULT: PASS"
