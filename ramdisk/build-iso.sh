#!/usr/bin/env bash
# build-iso.sh — assemble the Prospect inspection ramdisk as a UEFI-bootable
# ISO for the e2e lab's QEMU/OVMF guests.
#
#   ramdisk/build-iso.sh <prospect.server-URL> [output.iso] [inspection-token]
#
# The optional inspection token (or env PROSPECT_INSPECT_TOKEN) is baked into
# the kernel cmdline as prospect.token=…; the ramdisk agent reads it and sends
# it as X-Prospect-Token when POSTing the manifest (the single-use token that
# authorizes POST /api/v1/inspections — docs/notes/inspection-contract.md).
#
# PROSPECT_CMDLINE_EXTRA (env, optional) is appended verbatim to the kernel
# cmdline. This is how a provisioning ISO is built from the same agent/ISO
# pipeline (docs/notes/provisioning-contract.md), e.g.:
#   PROSPECT_CMDLINE_EXTRA="prospect.mode=provision prospect.image=… \
#     prospect.image_sha256=… prospect.seed=… prospect.report=…"
#
# Produces an El-Torito hybrid ISO (GRUB EFI) containing:
#   /boot/bzImage        nixpkgs stock kernel (6.x, virtio/AHCI as modules)
#   /boot/initrd.gz      minimal cpio: prospect-inspect as /init + the handful
#                        of decompressed .ko drivers it needs, with a load
#                        order resolved from the kernel's modules.dep
#   /boot/grub/grub.cfg  boots the kernel with the server URL baked into the
#                        cmdline (prospect.server=…, the contract's fixed
#                        in-guest discovery mechanism) + serial console.
#
# WHY a hand-rolled cpio initramfs and not u-root: u-root builds a Go-command
# initramfs but supplies no kernel and no answer for the nixpkgs kernel's
# out-of-tree virtio/AHCI *modules* — which the guest genuinely needs to see
# its disk and NIC. A tiny cpio with prospect-inspect as /init plus exactly
# those decompressed .ko files (loaded by the agent via finit_module) is
# smaller, fully under our control, and boots under OVMF unmodified. u-root
# stays the documented direction for a richer ramdisk (docs/02 §8); for this
# virtual-media-boot spike the cpio path is the lean, verifiable choice.
#
# Assumes the nix devShell PATH (grub-mkrescue, xorriso, mtools, xz, cpio,
# gzip, go) and the PROSPECT_KERNEL / PROSPECT_KERNEL_MODULES env the flake
# exports. Run via `nix develop` / hack/e2e/inspect-e2e.sh.
set -euo pipefail

SERVER_URL="${1:-}"
OUT_ISO="${2:-}"
INSPECT_TOKEN="${3:-${PROSPECT_INSPECT_TOKEN:-}}"
[ -n "${SERVER_URL}" ] || { echo "usage: build-iso.sh <prospect.server-URL> [output.iso] [inspection-token]" >&2; exit 1; }

RAMDISK_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${RAMDISK_DIR}/.." && pwd)"
OUT_ISO="${OUT_ISO:-${RAMDISK_DIR}/prospect-inspect.iso}"

# Seed drivers the QEMU/OVMF q35 guest needs: virtio NIC + AHCI/SATA disk
# (the lab defines disks on a sata bus, NICs as virtio) plus e1000 as a
# common-hardware hedge, plus af_packet — AF_PACKET is a module in this
# kernel and the DHCP client needs a raw packet socket ("address family not
# supported" without it). Transitive deps are resolved from modules.dep.
SEED_MODULES=(af_packet virtio_pci virtio_net ahci ata_piix sd_mod e1000)
CONSOLE="${PROSPECT_INSPECT_CONSOLE:-ttyS0,115200}"

log() { printf '>>> [build-iso] %s\n' "$*" >&2; }
die() { printf 'ERROR [build-iso]: %s\n' "$*" >&2; exit 1; }

for tool in go grub-mkrescue xorriso xz cpio gzip; do
  command -v "${tool}" >/dev/null 2>&1 || die "'${tool}' not on PATH — run inside 'nix develop'"
done

KERNEL="${PROSPECT_KERNEL:-}"
MODULES="${PROSPECT_KERNEL_MODULES:-}"
[ -n "${KERNEL}" ] && [ -f "${KERNEL}" ] || die "PROSPECT_KERNEL unset/missing — run inside 'nix develop'"
[ -n "${MODULES}" ] && [ -d "${MODULES}/lib/modules" ] || die "PROSPECT_KERNEL_MODULES unset/missing — run inside 'nix develop'"

MODVER="$(ls "${MODULES}/lib/modules" | head -1)"
MODROOT="${MODULES}/lib/modules/${MODVER}"
DEPFILE="${MODROOT}/modules.dep"
[ -f "${DEPFILE}" ] || die "modules.dep not found at ${DEPFILE}"
log "kernel ${MODVER}: ${KERNEL}"

WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT
ROOT="${WORK}/root"
mkdir -p "${ROOT}"/{proc,sys,dev,tmp,run,modules}

# --- 1. build the static agent as /init ------------------------------------
log "building prospect-inspect (CGO_ENABLED=0, static)"
( cd "${REPO_ROOT}" && GOTOOLCHAIN=local CGO_ENABLED=0 go build -trimpath \
    -ldflags '-s -w' -o "${ROOT}/init" ./cmd/prospect-inspect ) || die "go build failed"
chmod +x "${ROOT}/init"

# --- 2. resolve the module load order from modules.dep ---------------------
# Post-order DFS over each module's own dependency line yields a valid
# deps-first topological order regardless of intra-line ordering.
declare -A DEP_LINE SEEN
while IFS= read -r line; do
  key="${line%%:*}"                         # kernel/…/foo.ko.xz
  base="$(basename "${key}" .ko.xz)"
  # Everything after the first colon is the (possibly empty) dep list.
  DEP_LINE["${base}"]="${line#*:}"
done < "${DEPFILE}"

ORDER=()
resolve() {
  local mod="$1"
  [ -n "${SEEN[${mod}]:-}" ] && return 0
  SEEN[${mod}]=1
  local deps="${DEP_LINE[${mod}]:-}"
  if [ -n "${deps}" ]; then
    local dep base
    for dep in ${deps}; do
      base="$(basename "${dep}" .ko.xz)"
      [ "${base}" = "${mod}" ] && continue
      resolve "${base}"
    done
  fi
  ORDER+=("${mod}")
}
for m in "${SEED_MODULES[@]}"; do
  # A module with no dependencies has an empty (but present) dep entry, so
  # test key presence, not value emptiness.
  [ -v "DEP_LINE[${m}]" ] || { log "warn: seed module ${m} not in modules.dep, skipping"; continue; }
  resolve "${m}"
done

# --- 3. stage decompressed modules + load-order ----------------------------
: > "${ROOT}/modules/load-order"
for mod in "${ORDER[@]}"; do
  src="$(find "${MODROOT}/kernel" -name "${mod}.ko.xz" 2>/dev/null | head -1)"
  [ -n "${src}" ] || { log "warn: ${mod}.ko.xz not found, skipping"; continue; }
  xz -dc "${src}" > "${ROOT}/modules/${mod}.ko"
  echo "${mod}.ko" >> "${ROOT}/modules/load-order"
done
log "staged $(wc -l < "${ROOT}/modules/load-order") modules: ${ORDER[*]}"

# --- 4. build the initramfs cpio -------------------------------------------
log "building initramfs"
( cd "${ROOT}" && find . -print0 | cpio --null -o -H newc --quiet | gzip -9 ) > "${WORK}/initrd.gz"
log "initrd.gz: $(du -h "${WORK}/initrd.gz" | cut -f1)"

# --- 5. assemble the GRUB EFI ISO tree -------------------------------------
ISOTREE="${WORK}/iso"
mkdir -p "${ISOTREE}/boot/grub"
cp "${KERNEL}" "${ISOTREE}/boot/bzImage"
cp "${WORK}/initrd.gz" "${ISOTREE}/boot/initrd.gz"

# Bake the inspection token into the cmdline when supplied. It is a single-use,
# short-TTL credential (not a long-lived secret), and the ISO is a throwaway
# lab/boot artifact — but keep it off any shared/committed image.
TOKEN_ARG=""
if [ -n "${INSPECT_TOKEN}" ]; then
  TOKEN_ARG=" prospect.token=${INSPECT_TOKEN}"
fi

# Optional extra cmdline (provision mode parameters etc.), appended verbatim.
EXTRA_ARG=""
if [ -n "${PROSPECT_CMDLINE_EXTRA:-}" ]; then
  EXTRA_ARG=" ${PROSPECT_CMDLINE_EXTRA}"
fi

cat > "${ISOTREE}/boot/grub/grub.cfg" <<EOF
set timeout=0
set default=0
serial --unit=0 --speed=115200
terminal_input console serial
terminal_output console serial
menuentry "prospect-inspect" {
  echo "Loading Prospect inspection ramdisk (server=${SERVER_URL})"
  # console order matters: the LAST console= owns /dev/console — the agent's
  # stdout. Serial last so a file-backed serial device captures the agent log.
  # random.trust_cpu=on: initialize the crng from RDRAND where the CPU has
  # it — a tiny idle VM otherwise leaves getrandom(2) blocked (the agent also
  # credits jitter entropy itself as a fallback; see prospect-inspect).
  linux /boot/bzImage console=tty0 console=${CONSOLE} random.trust_cpu=on prospect.server=${SERVER_URL}${TOKEN_ARG}${EXTRA_ARG} panic=10
  initrd /boot/initrd.gz
}
EOF

log "grub.cfg cmdline: prospect.server=${SERVER_URL} console=${CONSOLE}${INSPECT_TOKEN:+ prospect.token=<${#INSPECT_TOKEN} chars>}${EXTRA_ARG}"

# --- 6. produce the hybrid ISO ---------------------------------------------
log "running grub-mkrescue -> ${OUT_ISO}"
grub-mkrescue -o "${OUT_ISO}" "${ISOTREE}" >/dev/null 2>&1 \
  || grub-mkrescue -o "${OUT_ISO}" "${ISOTREE}"   # rerun verbose on failure

[ -f "${OUT_ISO}" ] || die "grub-mkrescue did not produce ${OUT_ISO}"
log "ISO ready: ${OUT_ISO} ($(du -h "${OUT_ISO}" | cut -f1))"
