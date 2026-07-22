#!/usr/bin/env bash
# up.sh [N] — bring up the virtual rack: N UEFI VMs (default 3) defined in
# session libvirt (powered off, no OS) + sushy-emulator exposing each one as a
# Redfish System on http://127.0.0.1:8000 with basic auth.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

NODES="${1:-3}"
[[ "${NODES}" =~ ^[0-9]+$ ]] && [ "${NODES}" -ge 1 ] || die "usage: up.sh [N>=1]"

for tool in virsh qemu-img qemu-system-x86_64 sushy-emulator python3 curl jq; do
  command -v "${tool}" >/dev/null 2>&1 || die "'${tool}' not on PATH — run inside 'nix develop'"
done
[ -n "${PROSPECT_OVMF_CODE:-}" ] && [ -f "${PROSPECT_OVMF_CODE}" ] || die "PROSPECT_OVMF_CODE unset/missing — run inside 'nix develop'"

# Start from a clean slate (down.sh is idempotent).
"${E2E_DIR}/down.sh" --quiet

ensure_session_libvirt
mkdir -p "${STATE_DIR}"/{disks,nvram,pool,log}
echo "${NODES}" > "${STATE_DIR}/nodes"

# KVM if usable, TCG otherwise.
DOMAIN_TYPE=qemu
if [ -r /dev/kvm ] && [ -w /dev/kvm ]; then
  DOMAIN_TYPE=kvm
fi
log "domain type: ${DOMAIN_TYPE} $([ "${DOMAIN_TYPE}" = qemu ] && echo '(no usable /dev/kvm, falling back to TCG)')"

QEMU_BIN="$(command -v qemu-system-x86_64)"

# --- storage pool (sushy's VirtualMedia insert uploads ISOs into it) ---------
if ! "${VIRSH[@]}" pool-info "${POOL_NAME}" >/dev/null 2>&1; then
  "${VIRSH[@]}" pool-define /dev/stdin >/dev/null <<EOF
<pool type='dir'>
  <name>${POOL_NAME}</name>
  <target><path>${STATE_DIR}/pool</path></target>
</pool>
EOF
fi
"${VIRSH[@]}" pool-start "${POOL_NAME}" >/dev/null 2>&1 || true

# --- define the nodes --------------------------------------------------------
for i in $(seq 1 "${NODES}"); do
  name="${NODE_PREFIX}-${i}"
  disk="${STATE_DIR}/disks/${name}.qcow2"
  nvram="${STATE_DIR}/nvram/${name}_VARS.fd"
  mac="$(printf '52:54:00:be:ef:%02x' "${i}")"

  # Disk size is env-overridable so heavier demos (e.g. ubuntu-demo.sh, which
  # writes a ~2.5 GiB real OS image) can ask for more headroom; default 1 GiB
  # matches the ramdisk-only fleet-e2e/inspect demos.
  DISK_GIB="${PROSPECT_E2E_DISK_GIB:-1}"
  qemu-img create -q -f qcow2 "${disk}" "${DISK_GIB}G"

  "${VIRSH[@]}" define /dev/stdin >/dev/null <<EOF
<domain type='${DOMAIN_TYPE}'>
  <name>${name}</name>
  <memory unit='MiB'>256</memory>
  <vcpu>1</vcpu>
  <os>
    <type arch='x86_64' machine='q35'>hvm</type>
    <loader readonly='yes' type='pflash'>${PROSPECT_OVMF_CODE}</loader>
    <nvram template='${PROSPECT_OVMF_VARS}'>${nvram}</nvram>
    <boot dev='hd'/>
  </os>
  <features><acpi/></features>
  <on_poweroff>destroy</on_poweroff>
  <on_reboot>restart</on_reboot>
  <devices>
    <emulator>${QEMU_BIN}</emulator>
    <disk type='file' device='disk'>
      <driver name='qemu' type='qcow2'/>
      <source file='${disk}'/>
      <target dev='sda' bus='sata'/>
    </disk>
    <interface type='user'>
      <mac address='${mac}'/>
      <model type='virtio'/>
    </interface>
    <serial type='pty'><target port='0'/></serial>
    <console type='pty'/>
  </devices>
</domain>
EOF
  log "defined ${name} (mac ${mac}, powered off)"
done

# --- sushy-emulator ----------------------------------------------------------
# htpasswd for basic auth: sushy supports bcrypt digests only.
python3 - "${BMC_USER}" "${BMC_PASS}" > "${STATE_DIR}/htpasswd" <<'PY'
import bcrypt, sys
user, pw = sys.argv[1], sys.argv[2]
print(f"{user}:{bcrypt.hashpw(pw.encode(), bcrypt.gensalt()).decode()}")
PY

cat > "${STATE_DIR}/sushy.conf" <<EOF
SUSHY_EMULATOR_LISTEN_IP = '${SUSHY_IP}'
SUSHY_EMULATOR_LISTEN_PORT = ${SUSHY_PORT}
SUSHY_EMULATOR_LIBVIRT_URI = '${LIBVIRT_URI}'
SUSHY_EMULATOR_AUTH_FILE = '${STATE_DIR}/htpasswd'
SUSHY_EMULATOR_STORAGE_POOL = '${POOL_NAME}'
EOF

sushy-emulator --config "${STATE_DIR}/sushy.conf" \
  >> "${STATE_DIR}/log/sushy.log" 2>&1 &
echo $! > "${STATE_DIR}/sushy.pid"

for _ in $(seq 1 40); do
  if rf -o /dev/null -f "${REDFISH}/redfish/v1/" 2>/dev/null; then
    break
  fi
  kill -0 "$(cat "${STATE_DIR}/sushy.pid")" 2>/dev/null \
    || die "sushy-emulator died on startup (see ${STATE_DIR}/log/sushy.log)"
  sleep 0.5
done
rf -o /dev/null -f "${REDFISH}/redfish/v1/" \
  || die "sushy-emulator not answering on ${REDFISH} (see ${STATE_DIR}/log/sushy.log)"

log "sushy-emulator up: ${REDFISH}/redfish/v1 (user=${BMC_USER}, pid $(cat "${STATE_DIR}/sushy.pid"))"
log "rack ready: ${NODES} node(s). Try: hack/e2e/smoke.sh"
