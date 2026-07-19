#!/usr/bin/env bash
# build-image.sh — build the minimal UEFI-bootable RAW OS image the Prospect
# provisioning e2e writes to a target disk. Output is a zstd-compressed raw
# image plus the SHA-256 of the *uncompressed* bytes (the provisioning contract
# verifies the decompressed image against exactly this digest).
#
#   ramdisk/build-image.sh [out-dir]
#
# Produces in <out-dir> (default ramdisk/):
#   prospect-testimg.raw        the raw disk image (kept for local inspection)
#   prospect-testimg.raw.zst    zstd-compressed image (prospect.image=)
#   prospect-testimg.sha256     hex SHA-256 of the UNCOMPRESSED raw image
#
# The image is a GPT disk with one FAT32 ESP containing:
#   /EFI/BOOT/BOOTX64.EFI   GRUB-EFI standalone (removable-media fallback loader,
#                           the path OVMF boots with no NVRAM entry — i.e. a
#                           freshly-imaged disk) with an embedded grub.cfg that
#                           search-es for and boots /kernel + /initrd.
#   /kernel                 the nixpkgs stock kernel (same one the ramdisk uses)
#   /initrd                 cpio initramfs whose /init is ramdisk/seedboot — the
#                           cloud-init shim that consumes the NoCloud CIDATA seed
#                           the provisioning agent appends at runtime.
#
# There is deliberately NO CIDATA partition here: the provisioning agent creates
# it in the disk's free space at provision time (docs/notes/provisioning-contract.md).
#
# Assumes the nix devShell PATH + PROSPECT_KERNEL / PROSPECT_KERNEL_MODULES.
set -euo pipefail

RAMDISK_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${RAMDISK_DIR}/.." && pwd)"
OUT_DIR="${1:-${RAMDISK_DIR}}"
mkdir -p "${OUT_DIR}"

RAW="${OUT_DIR}/prospect-testimg.raw"
ZST="${OUT_DIR}/prospect-testimg.raw.zst"
SHA="${OUT_DIR}/prospect-testimg.sha256"

# Modules the seedboot initramfs needs: virtio NIC + AHCI/SATA disk + vfat (to
# mount the CIDATA seed) + the NLS codepages the vfat default mount pulls in.
SEED_MODULES=(virtio_pci virtio_net ahci ata_piix sd_mod vfat nls_cp437 nls_ascii nls_iso8859-1 nls_utf8)

# Image geometry. 256 MiB image leaves the rest of the (≥1 GiB) target disk free
# for the agent's appended CIDATA partition. ESP 128 MiB holds kernel+initrd.
IMG_SIZE="${PROSPECT_TESTIMG_SIZE:-268435456}"       # 256 MiB
ESP_SIZE="${PROSPECT_TESTIMG_ESP_SIZE:-134217728}"   # 128 MiB

log() { printf '>>> [build-image] %s\n' "$*" >&2; }
die() { printf 'ERROR [build-image]: %s\n' "$*" >&2; exit 1; }

for tool in go grub-mkstandalone cpio gzip xz zstd sha256sum; do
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
mkdir -p "${ROOT}"/{proc,sys,dev,tmp,run,mnt,modules}

# --- 1. seedboot as /init ----------------------------------------------------
log "building seedboot (CGO_ENABLED=0, static)"
( cd "${REPO_ROOT}" && GOTOOLCHAIN=local CGO_ENABLED=0 go build -trimpath \
    -ldflags '-s -w' -o "${ROOT}/init" ./ramdisk/seedboot ) || die "seedboot build failed"
chmod +x "${ROOT}/init"

# --- 2. resolve module load order (deps-first) from modules.dep --------------
declare -A DEP_LINE SEEN
while IFS= read -r line; do
  base="$(basename "${line%%:*}" .ko.xz)"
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
  [ -v "DEP_LINE[${m}]" ] || { log "warn: seed module ${m} not in modules.dep, skipping"; continue; }
  resolve "${m}"
done

: > "${ROOT}/modules/load-order"
for mod in "${ORDER[@]}"; do
  src="$(find "${MODROOT}/kernel" -name "${mod}.ko.xz" 2>/dev/null | head -1)"
  [ -n "${src}" ] || { log "warn: ${mod}.ko.xz not found, skipping"; continue; }
  xz -dc "${src}" > "${ROOT}/modules/${mod}.ko"
  echo "${mod}.ko" >> "${ROOT}/modules/load-order"
done
log "staged $(wc -l < "${ROOT}/modules/load-order") modules: ${ORDER[*]}"

# --- 3. initramfs cpio -------------------------------------------------------
log "building initramfs"
( cd "${ROOT}" && find . -print0 | cpio --null -o -H newc --quiet | gzip -9 ) > "${WORK}/initrd.gz"
log "initrd.gz: $(du -h "${WORK}/initrd.gz" | cut -f1)"

# --- 4. GRUB-EFI standalone loader -------------------------------------------
# Embedded grub.cfg searches every partition for /kernel (it lives on the ESP)
# and boots it — robust regardless of how firmware numbers the boot device.
cat > "${WORK}/grub.cfg" <<'EOF'
set timeout=0
set default=0
serial --unit=0 --speed=115200
terminal_input console serial
terminal_output console serial
menuentry "prospect-provisioned" {
  search --no-floppy --file --set=root /kernel
  echo "Booting provisioned disk image (seedboot cloud-init shim)"
  linux ($root)/kernel console=tty0 console=ttyS0,115200 random.trust_cpu=on panic=10
  initrd ($root)/initrd
}
EOF

log "building BOOTX64.EFI (grub-mkstandalone)"
grub-mkstandalone \
  --format=x86_64-efi \
  --modules="part_gpt fat search search_fs_file normal linux echo serial terminal test configfile" \
  --output="${WORK}/BOOTX64.EFI" \
  "boot/grub/grub.cfg=${WORK}/grub.cfg" \
  >/dev/null 2>&1 || grub-mkstandalone \
    --format=x86_64-efi \
    --modules="part_gpt fat search search_fs_file normal linux echo serial terminal test configfile" \
    --output="${WORK}/BOOTX64.EFI" \
    "boot/grub/grub.cfg=${WORK}/grub.cfg"
[ -f "${WORK}/BOOTX64.EFI" ] || die "grub-mkstandalone produced no EFI binary"

# --- 5. assemble the raw GPT/ESP image via go-diskfs (ramdisk/mkimage) -------
log "assembling raw image (${IMG_SIZE} bytes, ESP ${ESP_SIZE})"
( cd "${REPO_ROOT}" && GOTOOLCHAIN=local go run ./ramdisk/mkimage \
    --efi "${WORK}/BOOTX64.EFI" \
    --kernel "${KERNEL}" \
    --initrd "${WORK}/initrd.gz" \
    --out "${RAW}" \
    --size "${IMG_SIZE}" \
    --esp-size "${ESP_SIZE}" ) || die "mkimage failed"

# --- 6. hash (uncompressed) + zstd compress ----------------------------------
sha256sum "${RAW}" | awk '{print $1}' > "${SHA}"
log "uncompressed sha256: $(cat "${SHA}")"
zstd -q -f -19 "${RAW}" -o "${ZST}"
log "image ready: ${ZST} ($(du -h "${ZST}" | cut -f1), raw $(du -h "${RAW}" | cut -f1))"
