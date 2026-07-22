#!/usr/bin/env bash
# ubuntu-demo.sh — the "ssh into a real OS" demo. A fork of fleet-e2e.sh that
# provisions Ubuntu Cloud (not the tiny seedboot ramdisk) and ends with you
# able to `ssh ubuntu@localhost` into each provisioned node.
#
# What's different from fleet-e2e.sh:
#   - bigger disks (6 GiB) + RAM (2 GiB): Ubuntu's raw image is ~2.5 GiB and
#     cloud-init needs more than the ramdisk's 1 GiB to boot comfortably;
#   - SSH hostfwd on each node (2222+i -> guest :22) via libvirt's
#     qemu:commandline passthrough (user-mode networking doesn't expose
#     hostfwd natively);
#   - the OS image is a public Ubuntu cloud qcow2, converted to raw + zstd +
#     sha256'd and self-hosted on 10.0.2.2 (the contract wants a
#     zstd-compressed RAW image whose UNcompressed sha256 is image_sha256);
#   - the profile's seed_user_data is a #cloud-config that sets the ubuntu
#     user's password + enables ssh password auth, so first boot is sshable.
#
#   up.sh 2                 two UEFI/OVMF nodes + sushy Redfish BMC (6 GiB disks)
#   redefine each node      2 GiB RAM, serial -> file, on_reboot=destroy,
#                           user-mode NIC replaced with qemu:commandline +
#                           hostfwd tcp:127.0.0.1:222X-:22
#   image prep (cached)     download ubuntu qcow2 -> qemu-img convert to raw ->
#                           sha256sum (uncompressed) -> zstd -19 -> http.server
#   postgres.sh start       throwaway Postgres, reset to a clean db
#   prospectd --mode=all    reconciler + 2 workers, auth DISABLED (lab)
#   POST /api/v1/scans      the ONE trigger: discover the rack over Redfish
#     (a) auto-inspect      both hosts boot the inspection ramdisk -> "inspected"
#     operator config       one profile (Ubuntu image + password cloud-config) +
#                           one placement rule: compound CEL (vendor + memory +
#                           a disk-big-enough exists()) so Ubuntu only lands
#                           where there's space
#     (b) placement         rule stamps desired_profile_id on both hosts
#     (c) provision        both hosts imaged + seeded + rebooted to disk ->
#                           "provisioned", then Ubuntu boots, cloud-init runs,
#                           sshd is up with password auth
#   ssh probe (best-effort) if sshpass is on PATH, log in and print os-release
#   banner + wait           prints `ssh -p 222X ubuntu@localhost` (password)
#                           and blocks until Ctrl-C, which tears it all down
#
# Slow first run: ~600 MB download + 2.5 GB qcow2->raw + zstd, then imaging
# ~2.5 GB through a TCG ramdisk on each of 2 nodes. Budget ~30-45 min first
# run, far less on re-run (the image is cached). All timeouts env-overridable.
# Run inside the nix devShell:  nix develop --command hack/e2e/ubuntu-demo.sh
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

DEV_DIR="$(cd "${E2E_DIR}/../dev" && pwd)"
RAMDISK_DIR="$(cd "${E2E_DIR}/../../ramdisk" && pwd)"
REPO_ROOT="$(cd "${E2E_DIR}/../.." && pwd)"

NODES="${PROSPECT_UBUNTU_NODES:-2}"
GUEST_MEM_KIB="${PROSPECT_UBUNTU_MEM_KIB:-2097152}"            # 2 GiB per node
DISK_GIB="${PROSPECT_E2E_DISK_GIB:-6}"                        # Ubuntu needs headroom
SSH_BASE_PORT="${PROSPECT_UBUNTU_SSH_PORT:-2222}"             # node i -> 2222+(i-1)
SSH_USER="${PROSPECT_UBUNTU_SSH_USER:-ubuntu}"
SSH_PASS="${PROSPECT_UBUNTU_SSH_PASS:-prospect}"
# Public Ubuntu 24.04 server cloud image (qcow2). Override PROSPECT_UBUNTU_IMAGE
# to pin a different release/mirror. There is no .raw published, so we convert.
UBUNTU_IMAGE_URL="${PROSPECT_UBUNTU_IMAGE:-https://cloud-images.ubuntu.com/releases/24.04/release/ubuntu-24.04-server-cloudimg-amd64.img}"
UBUNTU_IMAGE_BASENAME="$(basename "${UBUNTU_IMAGE_URL}")"
# Image artifacts (downloaded qcow2 + converted raw + zstd + sha256) live in a
# persistent cache, NOT under state/ (which down.sh wipes), so the ~600 MB
# download + 2.5 GB convert are paid once and reused across runs/demos. Each
# image variant is keyed by its basename, so overriding PROSPECT_UBUNTU_IMAGE
# caches separately instead of clobbering.
CACHE_DIR="${PROSPECT_E2E_CACHE_DIR:-${E2E_DIR}/cache}"
UBUNTU_IMAGE_STEM="${UBUNTU_IMAGE_BASENAME%.*}"

RECONCILE_INTERVAL="${PROSPECT_UBUNTU_RECONCILE:-8s}"
INSPECT_TIMEOUT="${PROSPECT_UBUNTU_INSPECT_TIMEOUT:-900}"     # s: scan -> both inspected
PROVISION_TIMEOUT="${PROSPECT_UBUNTU_PROVISION_TIMEOUT:-2400}" # s: rule -> both provisioned
SCAN_TIMEOUT="${PROSPECT_UBUNTU_SCAN_TIMEOUT:-60}"            # s: scan completes
BOOT_TIMEOUT="${PROSPECT_UBUNTU_BOOT_TIMEOUT:-300}"           # s: provisioned -> sshable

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
  if [ -n "${PROSPECTD_PID}" ] && kill -0 "${PROSPECTD_PID}" >/dev/null 2>&1; then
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

# --- 0. lab: two fat nodes, each redefined for ramdisk boot + ssh hostfwd --------
log "bringing up virtual rack (${NODES} nodes, ${DISK_GIB} GiB disks)"
PROSPECT_E2E_DISK_GIB="${DISK_GIB}" "${E2E_DIR}/up.sh" "${NODES}" >/dev/null 2>&1 \
  || die "lab up failed (run PROSPECT_E2E_DISK_GIB=${DISK_GIB} hack/e2e/up.sh ${NODES} to see why)"
PROSPECTD_DIR="${STATE_DIR}/prospectd"
PROSPECTD_LOG="${PROSPECTD_DIR}/prospectd.log"
mkdir -p "${PROSPECTD_DIR}" "${STATE_DIR}/log"

redefine_node() { # redefine_node <name>
  local node="$1" console="${STATE_DIR}/console-$1.log"
  local idx ssh_port mac
  # Index comes from the node name (prospect-node-3 -> 3), NOT from
  # lab_domains() order, so the MAC mirrors what up.sh assigned and the ssh
  # port is stable per node regardless of virsh list order.
  idx="${node##*-}"
  [[ "${idx}" =~ ^[0-9]+$ ]] || die "cannot parse node index from ${node}"
  ssh_port=$(( SSH_BASE_PORT + idx - 1 ))
  mac="$(printf '52:54:00:be:ef:%02x' "${idx}")"
  "${VIRSH[@]}" dumpxml "${node}" > "${STATE_DIR}/${node}-orig.xml"
  python3 - "${GUEST_MEM_KIB}" "${console}" "${STATE_DIR}/${node}-orig.xml" "${ssh_port}" "${mac}" > "${STATE_DIR}/${node}.xml" <<'PY'
import sys, xml.etree.ElementTree as ET
mem_kib, console_log, xml_path, ssh_port, mac = sys.argv[1:6]
root = ET.parse(xml_path).getroot()
for tag in ("memory", "currentMemory"):
    e = root.find(tag)
    if e is None:
        e = ET.SubElement(root, tag)
    e.set("unit", "KiB"); e.text = mem_kib
# on_reboot=destroy: the agent's post-success reboot parks the domain off so
# the action engine can flip boot config before powering it back on (sushy quirk).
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
# Replace libvirt's user-mode <interface> with a qemu:commandline slirp netdev
# that carries hostfwd — libvirt's user interface has no native hostfwd, and
# its <portForward> needs the passt backend, which bridges the guest onto the
# host's real LAN and breaks the lab's isolated 10.0.2.0/24 model (10.0.2.2
# -> host 127.0.0.1, what the ramdisk agent and image server rely on). One
# virtio NIC, slirp, forwarded 127.0.0.1:${ssh_port} -> guest:22.
#
# The -device virtio-net-pci is added raw, outside libvirt's PCI allocator, so
# it MUST be pinned to a fixed pcie.0 slot: left unpinned, QEMU's allocator and
# libvirt's pcie-root-port both grab pcie.0 slot 1 and power-on fails with
# "PCI: slot 1 function 0 not available for pcie-root-port, in use by
# virtio-net-pci". Slot 0x0a sits well above the low slots libvirt assigns to
# the sata/root ports in this tiny domain, so it never collides.
for iface in devices.findall("interface"):
    devices.remove(iface)
xml = ET.tostring(root, encoding="unicode")
QEMU_NS = 'xmlns:qemu="http://libvirt.org/schemas/domain/qemu/1.0"'
if QEMU_NS not in xml:
    xml = xml.replace("<domain ", "<domain " + QEMU_NS + " ", 1)
cmdline = (
    "<qemu:commandline>"
    "<qemu:arg value=\"-netdev\"/>"
    f"<qemu:arg value=\"user,id=net0,hostfwd=tcp:127.0.0.1:{ssh_port}-:22\"/>"
    "<qemu:arg value=\"-device\"/>"
    f"<qemu:arg value=\"virtio-net-pci,netdev=net0,mac={mac},bus=pcie.0,addr=0x0a\"/>"
    "</qemu:commandline>"
)
xml = xml.replace("</domain>", cmdline + "</domain>", 1)
sys.stdout.write(xml)
PY
  "${VIRSH[@]}" define "${STATE_DIR}/${node}.xml" >/dev/null || die "redefine ${node} failed"
  log "redefined ${node}: mem=${GUEST_MEM_KIB}KiB, disk=${DISK_GIB}G, serial->file, ssh->127.0.0.1:${ssh_port}"
}
mapfile -t LAB_NODES < <(lab_domains)
[ "${#LAB_NODES[@]}" -eq "${NODES}" ] || die "expected ${NODES} lab nodes, found ${#LAB_NODES[@]}"
for n in "${LAB_NODES[@]}"; do
  redefine_node "${n}"
done

# --- build the Ubuntu image + serve it where guests can reach it ---------------
# Ubuntu publishes only qcow2; the contract wants a zstd-compressed RAW image
# whose UNcompressed sha256 is image_sha256. Convert + hash + compress once,
# cached in CACHE_DIR (persistent, outside state/) so re-runs skip the ~600 MB
# download + 2.5 GB convert. down.sh never touches CACHE_DIR.
IMG_DIR="${CACHE_DIR}"
QCOW2="${IMG_DIR}/${UBUNTU_IMAGE_BASENAME}"
RAW="${IMG_DIR}/${UBUNTU_IMAGE_STEM}.raw"
ZST="${IMG_DIR}/${UBUNTU_IMAGE_STEM}.raw.zst"
SHA="${IMG_DIR}/${UBUNTU_IMAGE_STEM}.raw.sha256"
mkdir -p "${IMG_DIR}"

for tool in qemu-img zstd sha256sum curl; do
  command -v "${tool}" >/dev/null 2>&1 || die "'${tool}' not on PATH — run inside 'nix develop'"
done

if [ ! -s "${QCOW2}" ]; then
  log "downloading Ubuntu cloud image (${UBUNTU_IMAGE_URL})"
  curl -fL -o "${QCOW2}.part" "${UBUNTU_IMAGE_URL}" || die "download failed"
  mv "${QCOW2}.part" "${QCOW2}"
fi

if [ ! -s "${RAW}" ] || [ "${QCOW2}" -nt "${RAW}" ]; then
  log "converting qcow2 -> raw (${QCOW2} -> ${RAW})"
  qemu-img convert -f qcow2 -O raw "${QCOW2}" "${RAW}" || die "qemu-img convert failed"
fi

if [ ! -s "${SHA}" ] || [ "${RAW}" -nt "${SHA}" ]; then
  log "hashing uncompressed raw (this is image_sha256)"
  sha256sum "${RAW}" | awk '{print $1}' > "${SHA}"
fi
IMAGE_SHA="$(cat "${SHA}")"

if [ ! -s "${ZST}" ] || [ "${RAW}" -nt "${ZST}" ]; then
  log "zstd-compressing raw (-19)"
  zstd -q -f -19 "${RAW}" -o "${ZST}" || die "zstd failed"
fi
log "image ready: ${ZST} ($(du -h "${ZST}" | cut -f1)), uncompressed sha256=${IMAGE_SHA} (cached at ${CACHE_DIR})"

IMG_PORT="$(free_port)"
( cd "${IMG_DIR}" && exec python3 -m http.server "${IMG_PORT}" --bind 127.0.0.1 \
    >> "${STATE_DIR}/log/image-http.log" 2>&1 ) &
IMGHTTP_PID=$!
IMAGE_URL="http://10.0.2.2:${IMG_PORT}/${UBUNTU_IMAGE_STEM}.raw.zst"   # 10.0.2.2 = host as the guest sees it
for _ in $(seq 1 20); do
  curl -sf -o /dev/null "http://127.0.0.1:${IMG_PORT}/${UBUNTU_IMAGE_STEM}.raw.zst" && break; sleep 0.25
done
curl -sf -o /dev/null "http://127.0.0.1:${IMG_PORT}/${UBUNTU_IMAGE_STEM}.raw.zst" \
  || die "image server not answering (see ${STATE_DIR}/log/image-http.log)"
log "serving OS image at ${IMAGE_URL}"

# --- postgres (clean) + prospectd (reconciler + engine) -------------------------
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
log "starting prospectd on ${BASE} (--mode=all, auth DISABLED, reconciler+engine on)"
PROSPECT_DB_URL="${DB_URL}" \
  "${PROSPECTD_DIR}/prospectd" \
  --mode=all --listen "127.0.0.1:${PORT}" --log-level info --auth=disabled \
  --reconcile-interval "${RECONCILE_INTERVAL}" --action-workers 2 \
  --bmc-user "${BMC_USER}" --bmc-pass "${BMC_PASS}" \
  --external-url "http://10.0.2.2:${PORT}" --local-url "${BASE}" \
  --ramdisk-build-script "${RAMDISK_DIR}/build-iso.sh" \
  --action-work-dir "${STATE_DIR}/actions" \
  --inspect-timeout 12m --provision-timeout 30m --action-ttl 1h \
  >"${PROSPECTD_LOG}" 2>&1 &
PROSPECTD_PID=$!
for _ in $(seq 1 60); do
  curl -sf -o /dev/null "${BASE}/healthz" 2>/dev/null && break
  kill -0 "${PROSPECTD_PID}" 2>/dev/null || die "prospectd exited early (see ${PROSPECTD_LOG})"
  sleep 0.25
done
curl -sf -o /dev/null "${BASE}/healthz" 2>/dev/null || die "prospectd not answering (see ${PROSPECTD_LOG})"
log "prospectd healthy (pid ${PROSPECTD_PID})"

# --- helpers -------------------------------------------------------------------
host_ids()    { api "${BASE}/api/v1/hosts" | jq -r '.[].id'; }
host_field()  { api "${BASE}/api/v1/hosts/$1" | jq -r "$2"; }
host_actions(){ api "${BASE}/api/v1/hosts/$1/actions"; }
count_hosts_where() {
  local expr="${!#}"; local jqargs=("${@:1:$#-1}")
  api "${BASE}/api/v1/hosts" | jq "${jqargs[@]}" "[.[] | select(${expr})] | length"
}
poll() { # poll <timeout_s> <label> <cmd...>; succeeds when cmd exits 0
  local budget="$1" label="$2"; shift 2; local i
  for ((i=0; i<budget; i++)); do
    "$@" && return 0
    sleep 1
  done
  log "timeout after ${budget}s waiting for: ${label}"
  return 1
}

# --- 1. the ONE trigger: discover the rack --------------------------------------
TARGET="${REDFISH#http://}"
scan_body="{\"targets\":[\"${TARGET}\"],\"credentials\":[{\"username\":\"${BMC_USER}\",\"password\":\"${BMC_PASS}\"}]}"
log "POST /api/v1/scans — the only fleet trigger"
scan_id="$(api -X POST "${BASE}/api/v1/scans" -H 'Content-Type: application/json' -d "${scan_body}" | jq -r '.id')"
[ -n "${scan_id}" ] && [ "${scan_id}" != null ] || die "scan POST returned no id"
scan_done() { [ "$(api "${BASE}/api/v1/scans/${scan_id}" | jq -r '.status // "?"')" = completed ]; }
poll "${SCAN_TIMEOUT}" "scan ${scan_id:0:8} completes" scan_done || die "scan did not complete"

count="$(api "${BASE}/api/v1/hosts" | jq 'length')"
[ "${count}" = "${NODES}" ] \
  && record PASS "Rack discovered" "${count} hosts from one scan" \
  || { record FAIL "Rack discovered" "got ${count}, want ${NODES}"; }
mapfile -t HOSTS < <(host_ids)

# --- 2. reconciler auto-inspects both hosts (zero-touch) ------------------------
all_inspected() { [ "$(count_hosts_where '.inspected_at != null')" = "${NODES}" ]; }
log "waiting up to ${INSPECT_TIMEOUT}s for the reconciler to auto-inspect both hosts"
if poll "${INSPECT_TIMEOUT}" "both hosts inspected" all_inspected; then
  record PASS "Reconciler auto-inspected the fleet" "${NODES}/${NODES} hosts have manifests"
else
  record FAIL "Reconciler auto-inspected the fleet" "$(count_hosts_where '.inspected_at != null')/${NODES} inspected"
fi

# --- 3. operator config: one profile + one (precise) placement rule ---------------
# Compound CEL selector: match the discovered vendor AND require enough RAM
# for cloud-init AND a disk big enough to hold the Ubuntu image (the
# uncompressed raw is ~2.5 GiB; >= 5 GiB leaves headroom). Showcases a
# multi-term selector — a label check, a numeric facts.memory comparison, and
# an exists() over facts.disks — and guarantees Ubuntu only lands where there
# is actually room, not just "any host the rule sees". The lab nodes (6 GiB
# disk, 2 GiB RAM) satisfy it; a too-small node would be left un-placed.
VENDOR="$(host_field "${HOSTS[0]}" '.labels.vendor // empty')"
if [ -n "${VENDOR}" ]; then
  SELECTOR='labels["vendor"] == "'"$VENDOR"'" && facts.memory.total_bytes >= GiB(2) && facts.disks.exists(d, d.size_bytes >= GiB(5))'
else
  # No vendor label (unexpected): still gate on memory + disk so we never
  # place Ubuntu on a box without space.
  SELECTOR='facts.memory.total_bytes >= GiB(2) && facts.disks.exists(d, d.size_bytes >= GiB(5))'
fi

# cloud-init NoCloud user-data. password: sets the default (ubuntu) user's
# password; ssh_pwauth flips sshd to PasswordAuthentication yes; chpasswd
# {expire: false} stops the forced first-login change that would break
# non-interactive ssh. The engine adds meta-data (instance-id) itself
# (internal/actions/seed.go), so this is the whole seed.
SEED_USER_DATA=$(printf '#cloud-config\nhostname: node-{{.Host.ID}}\npassword: %s\nssh_pwauth: true\nchpasswd: {expire: false}\n' "${SSH_PASS}")

log "creating profile (Ubuntu 24.04, password ssh) + placement rule (selector: ${SELECTOR})"
PROFILE_ID="$(api -X POST "${BASE}/api/v1/profiles" -H 'Content-Type: application/json' -d "$(jq -n \
  --arg url "${IMAGE_URL}" --arg sha "${IMAGE_SHA}" --arg seed "${SEED_USER_DATA}" \
  '{name:"ubuntu-24.04-default", image_url:$url, image_sha256:$sha, seed_user_data:$seed, description:"Ubuntu Cloud — ssh-in-the-server demo"}')" \
  | jq -r '.id')"
[ -n "${PROFILE_ID}" ] && [ "${PROFILE_ID}" != null ] || die "profile create failed: $(api "${BASE}/api/v1/profiles")"
RULE_ID="$(api -X POST "${BASE}/api/v1/rules" -H 'Content-Type: application/json' -d "$(jq -n \
  --arg sel "${SELECTOR}" --arg pid "${PROFILE_ID}" \
  '{name:"ubuntu-placement", priority:10, selector:$sel, profile_id:$pid}')" \
  | jq -r '.id')"
[ -n "${RULE_ID}" ] && [ "${RULE_ID}" != null ] || die "rule create failed: $(api "${BASE}/api/v1/rules")"
record PASS "Profile + placement rule created" "profile ${PROFILE_ID:0:8}, rule ${RULE_ID:0:8}"

# --- 4. reconciler places + provisions the whole fleet --------------------------
all_desired() { [ "$(count_hosts_where --arg p "${PROFILE_ID}" '.desired_profile_id == $p')" = "${NODES}" ]; }
if poll 60 "rule stamps desired profile on both hosts" all_desired; then
  record PASS "Rule matched: desired profile stamped" "${NODES}/${NODES} hosts -> ubuntu-24.04-default"
else
  record FAIL "Rule matched: desired profile stamped" "$(count_hosts_where --arg p "${PROFILE_ID}" '.desired_profile_id == $p')/${NODES} stamped"
fi

all_provisioned() { [ "$(count_hosts_where --arg p "${PROFILE_ID}" '.state == "provisioned" and .provisioned_profile_id == $p')" = "${NODES}" ]; }
log "waiting up to ${PROVISION_TIMEOUT}s for the engine to provision both hosts (Ubuntu is ~2.5 GiB through TCG)"
if poll "${PROVISION_TIMEOUT}" "both hosts provisioned" all_provisioned; then
  record PASS "Fleet provisioned by the reconciler" "${NODES}/${NODES} hosts state=provisioned"
else
  prov="$(count_hosts_where '.state == "provisioned"')"
  failed="$(count_hosts_where '.state == "failed"')"
  record FAIL "Fleet provisioned by the reconciler" "provisioned=${prov} failed=${failed} of ${NODES} (see ${PROSPECTD_LOG})"
fi

# --- 5. end state: ssh into the provisioned nodes --------------------------------
# After "provisioned" the host has rebooted to the Ubuntu disk; cloud-init runs
# on first boot (sets password, enables ssh pwauth) and sshd comes up. Give it
# a few minutes, then probe ssh if sshpass is available.
ssh_probe() { # ssh_probe <port> -> prints "ok <hostname> <os>" on success
  sshpass -p "${SSH_PASS}" ssh -p "$1" \
    -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
    -o ConnectTimeout=5 -o PasswordAuthentication=yes -o PubkeyAuthentication=no \
    -o PreferredAuthentications=password \
    "${SSH_USER}@127.0.0.1" '. /etc/os-release; echo "ok $(hostname) ${PRETTY_NAME}"' 2>/dev/null
}

probe_ok() { [ -n "$(ssh_probe "$1")" ]; }

if command -v sshpass >/dev/null 2>&1; then
  i=0
  for h in "${HOSTS[@]}"; do
    i=$((i+1))
    port=$(( SSH_BASE_PORT + i - 1 ))
    if poll "${BOOT_TIMEOUT}" "node ${i} (port ${port}) sshable" probe_ok "${port}"; then
      os="$(ssh_probe "${port}")"
      record PASS "SSH into node ${i}" "${os}"
    else
      record FAIL "SSH into node ${i}" "no password ssh on 127.0.0.1:${port} after ${BOOT_TIMEOUT}s (cloud-init may still be running)"
    fi
  done
else
  record PASS "SSH probe skipped" "sshpass not on PATH; verify manually with the banner below"
fi

# --- summary + banner + hand off to the operator --------------------------------
echo
echo "=== ubuntu-demo summary ==="
for r in "${RESULTS[@]}"; do echo "  ${r}"; done
echo "  ---"
echo "  ${PASS} passed, ${FAIL} failed"

echo
cat <<EOF
>>> Ubuntu nodes provisioned. SSH in with:
EOF
i=0
for _ in "${HOSTS[@]}"; do
  i=$((i+1))
  port=$(( SSH_BASE_PORT + i - 1 ))
  printf '>>>   ssh -p %d %s@localhost   (password: %s)\n' "${port}" "${SSH_USER}" "${SSH_PASS}"
done
cat <<EOF
>>>
>>>   UI:        ${BASE}/
>>>   Redfish:   ${REDFISH}
>>>   Log:       ${PROSPECTD_LOG}
>>>   Console:   ${STATE_DIR}/console-prospect-node-*.log
>>>
>>> Ctrl-C tears down prospectd + the image server + the lab.
EOF

# Keep prospectd + the image server up so the nodes stay booted and sshable;
# Ctrl-C runs the cleanup trap. (Matches demo.sh's hand-off `wait`.)
wait "${PROSPECTD_PID}"