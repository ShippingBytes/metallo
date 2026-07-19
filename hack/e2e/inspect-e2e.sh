#!/usr/bin/env bash
# inspect-e2e.sh — end-to-end proof of the Phase 2 inspection loop against the
# virtual rack, and the concrete measurement of Prospect's riskiest assumption:
# does Redfish virtual-media boot actually work? (docs/02 §10 #1).
#
#   up.sh 1                       one UEFI/OVMF node + sushy Redfish BMC
#   redefine the node             bump RAM (the stock 256 MB is too small for
#                                 the ramdisk) + log its serial console to a
#                                 file — both are "adjust the domain in your
#                                 script" tweaks, up.sh is left untouched
#   manifest_stub.py              stand-in for POST /api/v1/inspections
#                                 (the real receiver is a concurrent agent's;
#                                 this test stands alone without it)
#   build-iso.sh                  bake prospect.server=http://10.0.2.2:PORT
#                                 (slirp: the host as seen from the guest) into
#                                 a UEFI-bootable inspection ISO
#   http.server                   serve the ISO so sushy can fetch+insert it
#   prospectd inspect --wait      insert vmedia, one-shot CD boot, power on,
#                                 wait for the guest to power itself off
#   assert                        a manifest arrived: schema_version==1,
#                                 system_uuid == domain UUID, memory>0,
#                                 >=1 disk, >=1 nic
#
# If the sushy virtual-media boot does not produce a manifest within the
# timeout, the script falls back to attaching the ISO directly to the domain
# via virsh (a clearly-labelled DEVIATION) so the ramdisk agent is still
# exercised and the vmedia-boot limitation is recorded, not hidden.
#
# Idempotent, non-interactive, honest exit code; tears everything down on exit
# via an EXIT trap. Run inside the nix devShell (qemu, sushy, grub, go).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

RAMDISK_DIR="$(cd "${E2E_DIR}/../../ramdisk" && pwd)"
REPO_ROOT="$(cd "${E2E_DIR}/../.." && pwd)"

NODE="${NODE_PREFIX}-1"
GUEST_MEM_KIB="${PROSPECT_INSPECT_MEM_KIB:-1048576}"   # 1 GiB for the ramdisk
INSPECT_TIMEOUT="${PROSPECT_INSPECT_TIMEOUT:-300}"      # s to wait for poweroff
MANIFEST_WAIT="${PROSPECT_INSPECT_MANIFEST_WAIT:-30}"   # s to wait for capture

STUB_PID=""; ISOHTTP_PID=""
DEVIATION=""
MANIFEST=""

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

MANIFEST="${STATE_DIR}/manifest.json"
CONSOLE_LOG="${STATE_DIR}/console-${NODE}.log"
ISO="${STATE_DIR}/prospect-inspect.iso"

# The domain UUID is, in this lab, the Redfish System Id AND the guest's
# SMBIOS product UUID — the key the manifest's system_uuid must match.
DOM_UUID="$("${VIRSH[@]}" domuuid "${NODE}" 2>/dev/null)" || die "cannot read domuuid for ${NODE}"
DOM_UUID="$(tr '[:upper:]' '[:lower:]' <<<"${DOM_UUID}" | tr -d '[:space:]')"
log "node ${NODE} uuid=${DOM_UUID}"

# --- redefine the node: more RAM + serial console to a file ------------------
# The stock up.sh node has 256 MiB (fine for powered-off Redfish inventory) and
# a pty serial (uncapturable). The ramdisk needs more RAM and we want its boot
# log on disk for an honest measurement. Both are edits to *our* run's domain,
# not to up.sh.
log "redefining ${NODE}: mem=${GUEST_MEM_KIB}KiB + serial->file"
"${VIRSH[@]}" dumpxml "${NODE}" > "${STATE_DIR}/${NODE}-orig.xml"
# NB: the heredoc is python's stdin (the program), so the XML must travel via
# a file path in argv, not a pipe.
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
devices = root.find("devices")
# Drop existing serial/console, add a file-backed serial + matching console.
for tag in ("serial", "console"):
    for e in devices.findall(tag):
        devices.remove(e)
s = ET.SubElement(devices, "serial", {"type": "file"})
ET.SubElement(s, "source", {"path": console_log})
ET.SubElement(s, "target", {"port": "0"})
c = ET.SubElement(devices, "console", {"type": "file"})
ET.SubElement(c, "source", {"path": console_log})
ET.SubElement(c, "target", {"type": "serial", "port": "0"})
sys.stdout.write(ET.tostring(root, encoding="unicode"))
PY
"${VIRSH[@]}" define "${STATE_DIR}/${NODE}.xml" >/dev/null || die "redefine ${NODE} failed"

# --- manifest capture stub ---------------------------------------------------
STUB_PORT="$(free_port)"
rm -f "${MANIFEST}"
python3 "${E2E_DIR}/manifest_stub.py" --host 127.0.0.1 --port "${STUB_PORT}" --out "${MANIFEST}" \
  >> "${STATE_DIR}/log/manifest-stub.log" 2>&1 &
STUB_PID=$!
sleep 1
kill -0 "${STUB_PID}" 2>/dev/null || die "manifest stub died (see ${STATE_DIR}/log/manifest-stub.log)"
# From the guest, the host is 10.0.2.2 (QEMU user-mode/slirp gateway).
SERVER_URL="http://10.0.2.2:${STUB_PORT}"
log "manifest stub on 127.0.0.1:${STUB_PORT} (guest sees ${SERVER_URL})"

# --- mint an inspection token ------------------------------------------------
# Phase 1 security: POST /api/v1/inspections requires a single-use token in
# X-Prospect-Token (docs/notes/inspection-contract.md). Against real prospectd
# you would mint it via `POST /api/v1/inspection-tokens` (admin); this test
# drives the manifest_stub, which only checks the header is *present*, so a
# locally-generated random token is sufficient to exercise the ramdisk's
# read-cmdline-and-send path end-to-end.
INSPECT_TOKEN="e2e-$(head -c16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
log "minted inspection token (${#INSPECT_TOKEN} chars) for X-Prospect-Token"

# --- build the inspection ISO with the server + token baked in ---------------
log "building inspection ISO (server=${SERVER_URL})"
"${RAMDISK_DIR}/build-iso.sh" "${SERVER_URL}" "${ISO}" "${INSPECT_TOKEN}" >> "${STATE_DIR}/log/build-iso.log" 2>&1 \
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

# --- build prospectd ---------------------------------------------------------
log "building prospectd"
( cd "${REPO_ROOT}" && GOTOOLCHAIN=local go build -o "${STATE_DIR}/prospectd" ./cmd/prospectd ) \
  || die "prospectd build failed"

# --- drive the inspection via Redfish virtual media (the real path) ----------
manifest_present() { [ -s "${MANIFEST}" ]; }

log "prospectd inspect (virtual media boot) — this measures vmedia-boot reliability"
set +e
"${STATE_DIR}/prospectd" inspect \
  --endpoint "${SUSHY_IP}:${SUSHY_PORT}" --scheme http \
  --cred "${BMC_USER}:${BMC_PASS}" \
  --system "${DOM_UUID}" --iso-url "${ISO_URL}" \
  --wait --timeout "${INSPECT_TIMEOUT}s" 2>&1 | sed 's/^/    inspect| /'
inspect_rc=${PIPESTATUS[0]}
set -e
log "prospectd inspect exited rc=${inspect_rc}"

# Give the stub a moment to persist the body if the POST landed right at power-off.
for _ in $(seq 1 "${MANIFEST_WAIT}"); do manifest_present && break; sleep 1; done

# --- fallback: direct virsh cdrom attach (DEVIATION, clearly labelled) -------
if ! manifest_present; then
  log "NO manifest via sushy virtual media — falling back to direct virsh cdrom boot (DEVIATION)"
  DEVIATION="sushy/OVMF virtual-media boot did not boot the ramdisk; used direct virsh cdrom attach + boot-order override instead"
  "${VIRSH[@]}" destroy "${NODE}" >/dev/null 2>&1 || true
  # Attach the ISO as a cdrom and force the domain to boot from it.
  python3 - "${STATE_DIR}/${NODE}.xml" "${ISO}" > "${STATE_DIR}/${NODE}-cdrom.xml" <<'PY'
import sys, xml.etree.ElementTree as ET
xml_path, iso = sys.argv[1], sys.argv[2]
tree = ET.parse(xml_path); root = tree.getroot()
os_e = root.find("os")
for b in os_e.findall("boot"):
    os_e.remove(b)
ET.SubElement(os_e, "boot", {"dev": "cdrom"})
ET.SubElement(os_e, "boot", {"dev": "hd"})
devices = root.find("devices")
d = ET.SubElement(devices, "disk", {"type": "file", "device": "cdrom"})
ET.SubElement(d, "driver", {"name": "qemu", "type": "raw"})
ET.SubElement(d, "source", {"file": iso})
ET.SubElement(d, "target", {"dev": "sdc", "bus": "sata"})
ET.SubElement(d, "readonly")
sys.stdout.write(ET.tostring(root, encoding="unicode"))
PY
  "${VIRSH[@]}" define "${STATE_DIR}/${NODE}-cdrom.xml" >/dev/null || die "cdrom redefine failed"
  "${VIRSH[@]}" start "${NODE}" >/dev/null || die "start ${NODE} (cdrom) failed"
  log "waiting up to ${INSPECT_TIMEOUT}s for the guest to inspect + power off"
  for _ in $(seq 1 "${INSPECT_TIMEOUT}"); do
    manifest_present && break
    [ "$("${VIRSH[@]}" domstate "${NODE}" 2>/dev/null)" = "shut off" ] && break
    sleep 1
  done
  for _ in $(seq 1 "${MANIFEST_WAIT}"); do manifest_present && break; sleep 1; done
fi

# --- assertions on the captured manifest -------------------------------------
if manifest_present; then
  record PASS "Manifest received" "$(wc -c < "${MANIFEST}") bytes${DEVIATION:+ (via fallback)}"
else
  record FAIL "Manifest received" "no manifest after inspection (see ${CONSOLE_LOG})"
fi

jqm() { jq -r "$1" "${MANIFEST}" 2>/dev/null; }
if manifest_present; then
  sv="$(jqm '.schema_version')"
  [ "${sv}" = "1" ] && record PASS "schema_version == 1" "${sv}" \
                    || record FAIL "schema_version == 1" "got ${sv}"

  muuid="$(jqm '.system_uuid' | tr '[:upper:]' '[:lower:]')"
  [ "${muuid}" = "${DOM_UUID}" ] && record PASS "system_uuid matches domain" "${muuid}" \
                                 || record FAIL "system_uuid matches domain" "manifest=${muuid} domain=${DOM_UUID}"

  mem="$(jqm '.facts.memory.total_bytes')"
  { [ -n "${mem}" ] && [ "${mem}" != null ] && [ "${mem}" -gt 0 ]; } 2>/dev/null \
    && record PASS "memory.total_bytes > 0" "${mem}" \
    || record FAIL "memory.total_bytes > 0" "got ${mem}"

  ndisks="$(jqm '.facts.disks | length')"
  { [ -n "${ndisks}" ] && [ "${ndisks}" -ge 1 ]; } 2>/dev/null \
    && record PASS "at least 1 disk" "${ndisks} disk(s)" \
    || record FAIL "at least 1 disk" "got ${ndisks}"

  nnics="$(jqm '.facts.nics | length')"
  { [ -n "${nnics}" ] && [ "${nnics}" -ge 1 ]; } 2>/dev/null \
    && record PASS "at least 1 nic" "${nnics} nic(s)" \
    || record FAIL "at least 1 nic" "got ${nnics}"

  # The stub rejects a POST without X-Prospect-Token (401) — so a captured
  # manifest already proves the header travelled; assert the stub logged it too.
  if grep -q "X-Prospect-Token present" "${STATE_DIR}/log/manifest-stub.log" 2>/dev/null; then
    record PASS "inspection token sent (X-Prospect-Token)" "header seen by stub"
  else
    record FAIL "inspection token sent (X-Prospect-Token)" "stub logged no token header"
  fi
fi

# --- summary -----------------------------------------------------------------
echo
echo "=== inspect-e2e summary ==="
for r in "${RESULTS[@]}"; do echo "  ${r}"; done
echo "  ---"
echo "  ${PASS} passed, ${FAIL} failed"
if [ -n "${DEVIATION}" ]; then
  echo "  DEVIATION: ${DEVIATION}"
  echo "  Phase 0 risk register: Redfish virtual-media boot (docs/02 §10 #1) did"
  echo "  NOT work in this sushy/OVMF lab configuration — iPXE/alternate boot path"
  echo "  matters more, not less. Details in ${CONSOLE_LOG}."
fi
if manifest_present; then
  echo "  --- captured manifest (trimmed) ---"
  jq '{schema_version, system_uuid, collected_at,
       system: .facts.system, cpu: .facts.cpu, memory: .facts.memory,
       disks: (.facts.disks|length), nics: (.facts.nics|length),
       disk0: .facts.disks[0], nic0: .facts.nics[0]}' "${MANIFEST}" 2>/dev/null | sed 's/^/  /'
fi
if [ "${FAIL}" -ne 0 ]; then
  echo "  --- guest console (tail) ---"
  tail -n 30 "${CONSOLE_LOG}" 2>/dev/null | tr -d '\000' | sed 's/^/  /'
  echo "  RESULT: FAIL"
  exit 1
fi
echo "  RESULT: PASS${DEVIATION:+ (with deviation — see above)}"
