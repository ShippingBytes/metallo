# e2e lab — a virtual rack with Redfish BMCs, no hardware, no root

This directory stands up a hardware-free "rack" for developing and testing
Prospect's discovery/BMC path (the Phase 0 `prospect scan` spike targets it):

- **N UEFI VMs** (`prospect-node-1..N`) defined in **libvirt qemu:///session**
  (rootless). Tiny 1 GB qcow2 disks, OVMF firmware, no OS — they never need to
  boot anything. Powered-off defined domains are enough for Redfish inventory
  and power tests. KVM is used when `/dev/kvm` is usable, TCG otherwise.
- **sushy-emulator** (OpenStack sushy-tools) bound to `127.0.0.1:8000`, backed
  by the same libvirt session — every VM shows up as a Redfish
  `ComputerSystem` with inventory, power actions, boot override, and (libvirt
  driver) virtual media.

All runtime state (disks, NVRAM, ISO scratch, logs, pidfiles) lives in
`hack/e2e/state/`, which is gitignored and fully removed by `down.sh`.

## Usage

Everything assumes the dev shell (`nix develop`, or `direnv allow` once):

```console
$ hack/e2e/up.sh 3        # define 3 nodes + start sushy (default N=3)
$ hack/e2e/smoke.sh       # PASS/FAIL per check, non-zero exit on failure
$ hack/e2e/down.sh        # kill sushy, undefine VMs, rm -rf state/ (idempotent)
```

Poke at it manually:

```console
$ curl -u admin:prospect0 http://127.0.0.1:8000/redfish/v1/Systems | jq
$ virsh list --all         # LIBVIRT_DEFAULT_URI=qemu:///session is set by the shell
```

## BMC credentials

sushy runs with HTTP **basic auth enabled** (bcrypt htpasswd generated at
`up.sh` time). Defaults, overridable via env before `up.sh`:

| env var             | default     | meaning                 |
|---------------------|-------------|-------------------------|
| `PROSPECT_BMC_USER` | `admin`     | Redfish username        |
| `PROSPECT_BMC_PASS` | `prospect0` | Redfish password        |
| `PROSPECT_BMC_IP`   | `127.0.0.1` | sushy bind address      |
| `PROSPECT_BMC_PORT` | `8000`      | sushy bind port         |

`smoke.sh` reads the same variables, so an overridden lab still smokes.

Note: like most real BMCs, sushy leaves the ServiceRoot (`/redfish/v1/`)
readable without credentials; everything below it requires auth. Prospect's
unauthenticated-ServiceRoot probe works against this lab as it would against
real hardware.

## What smoke.sh checks

1. `GET /redfish/v1/` answers with a `RedfishVersion`.
2. Unauthenticated `GET /redfish/v1/Systems` is rejected with 401.
3. `/redfish/v1/Systems` lists exactly N members.
4. `ComputerSystem.Reset` `On` then `ForceOff` on one system — verified
   against `virsh domstate` (the VM really starts and stops).
5. `VirtualMedia.InsertMedia` of a dummy ISO (built with xorriso, served from
   a throwaway localhost HTTP server) succeeds — or is cleanly reported as
   unsupported by sushy. Media is ejected afterwards.

## Auth (Phase 1 security)

`e2e.sh` runs `prospectd` with **authentication enabled** (the default) against
a local **dex** OIDC issuer started by `hack/dev/dex.sh` (issuer
`http://127.0.0.1:5556`). dex is a pure IdP; prospectd is a relying party and
never stores passwords (docs/02-architecture.md §6). Two static lab users:

| user                 | password          | role   |
|----------------------|-------------------|--------|
| `admin@prospect.lab` | `prospect-admin`  | admin  |
| `viewer@prospect.lab`| `prospect-viewer` | viewer |

dex's static-password (local) connector emits **no groups claim**, so the lab
maps roles by **email** (`--auth-admin-email` / `--auth-viewer-email`). The
group→role path (`--auth-admin-group`/`--auth-viewer-group`, default
`prospect-admins`/`prospect-viewers`) is the production mechanism and is
covered by unit tests with signed-JWT fixtures (`internal/auth`).

`e2e.sh` obtains bearer id_tokens via dex's **password grant** (curl) and
asserts: unauthenticated `GET /api/v1/hosts` → 401; viewer `GET hosts` → 200
but `POST /api/v1/scans` → 403; the admin discovery loop; `GET /api/v1/audit`
(admin-only) shows the scan POST by `admin@prospect.lab`; and unauthenticated
`GET /` → 302 `/login`. Manual dex control:

```console
$ hack/dev/dex.sh start|stop|status
```

### Inspection tokens

`POST /api/v1/inspections` now requires a single-use token in `X-Prospect-Token`
(docs/notes/inspection-contract.md). An admin mints one via
`POST /api/v1/inspection-tokens`; `ramdisk/build-iso.sh <server> <iso> <token>`
bakes it into the ISO cmdline as `prospect.token=`, and `prospect-inspect`
sends it. `inspect-e2e.sh` mints a local token and passes it through;
`manifest_stub.py` rejects a POST with no header (401) and asserts the header
arrived.

## Implementation notes / caveats

- **Session daemon**: scripts auto-start a per-user libvirt daemon
  (`virtqemud`, fallback `libvirtd`) if `qemu:///session` isn't answering.
  `down.sh` leaves the daemon running (it may be in use by other tooling; it
  costs nothing and idles out).
- **Systems == all session domains**: sushy's libvirt backend exposes *every*
  domain in `qemu:///session`. If you keep unrelated session VMs on this
  machine, the exact-N smoke check will over-count.
- **Storage pool**: virtual media inserts upload the ISO into a dir-backed
  libvirt pool `prospect-e2e` (under `state/pool/`), created by `up.sh` and
  removed by `down.sh`.
- **Firmware**: OVMF paths come from the dev shell (`PROSPECT_OVMF_CODE`,
  `PROSPECT_OVMF_VARS`), wired as explicit pflash loader + per-node NVRAM
  under `state/nvram/` — no reliance on libvirt firmware auto-discovery.
- sushy log: `state/log/sushy.log`; pid: `state/sushy.pid`.

## Inspection e2e (Phase 2)

`inspect-e2e.sh` proves the in-band inspection loop end-to-end on one node:
build the inspection ramdisk ISO (`ramdisk/build-iso.sh`, GRUB-EFI +
nixpkgs kernel + `cmd/prospect-inspect` as `/init`), serve it over localhost
HTTP, then `prospectd inspect` drives the Redfish flow — VirtualMedia insert,
one-shot Cd boot override, power on, poll until the guest powers itself off —
and asserts the manifest that lands on a capture stub
(`manifest_stub.py`, which mimics the contract's `202 {"snapshot_id"}`).

```console
$ nix develop --command hack/e2e/inspect-e2e.sh
```

Notes / lab-specific mechanics:

- **Guest→host networking is QEMU user-mode (slirp)**: the ramdisk agent
  reaches the host at `10.0.2.2`, which is what gets baked into
  `prospect.server=` on the ISO's kernel cmdline. No root, no bridges.
- The script **redefines the node** before inspecting: RAM is raised to 1 GiB
  (up.sh's 256 MiB is plenty for powered-off Redfish tests, too small for a
  kernel+initramfs), and the serial console is switched from pty to a file
  (`state/console-<node>.log`) so the agent's log is captured.
- sushy inserts the ISO by **downloading it into the `prospect-e2e` pool**
  and attaching it as a SATA cdrom; the boot override is applied as
  per-device `<boot order>` XML. Do not PATCH `BootSourceOverrideMode`
  against sushy — its libvirt driver rebuilds the `<loader>` element and
  wipes the explicit OVMF pflash config (internal/bmc.SetBootOverride
  deliberately omits it).
- If virtual-media boot fails to produce a manifest, the script falls back to
  a **direct virsh cdrom attach** and says so loudly (`DEVIATION`) — the
  point of the spike is measuring vmedia-boot reliability, not hiding it.

## Provisioning e2e (Phase 3)

`provision-e2e.sh` proves the provisioning ramdisk end-to-end on one node,
stub-based like the Phase 2 spike (the server-side reconciler/action engine is
a later wave; `provision_stub.py` records the contract traffic —
docs/notes/provisioning-contract.md):

```console
$ nix develop --command hack/e2e/provision-e2e.sh
```

The flow: `ramdisk/build-image.sh` builds a minimal UEFI-bootable raw OS image
(GRUB-EFI ESP + nixpkgs kernel + `ramdisk/seedboot`, a cloud-init NoCloud shim
— see below) and compresses it with zstd; the same inspection ISO pipeline
(`build-iso.sh` with `PROSPECT_CMDLINE_EXTRA`) bakes
`prospect.mode=provision` plus image/sha256/seed/report URLs into the agent's
cmdline; `prospectd inspect` (without `--wait` — the BMC choreography is
mode-agnostic) vmedia-boots the node; the agent writes the image to
`/dev/sda`, verifies the decompressed SHA-256, appends a FAT32 `CIDATA`
partition carrying the NoCloud seed tar, POSTs start→step→success reports,
and reboots. The script then plays the future action engine (eject media,
boot override Hdd, power on) and asserts the guest **boots from disk** and
that seedboot applied the seed: hostname set and a `runcmd` marker GET
arriving at the stub — the cloud-init proof.

Lab-specific mechanics, all measured and recorded in the contract doc:

- **Test image**: built in-repo (`build-image.sh` + `ramdisk/mkimage`, the
  same go-diskfs the agent uses) rather than fetching e.g. Alpine's cloud
  image at runtime — no network dependency in the e2e, byte-reproducible
  inputs from the nix devShell, and a real cloud-init would boot far slower
  under TCG. `seedboot` implements exactly the NoCloud subset the test
  asserts (CIDATA vfat discovery, hostname, `runcmd` curl) and idles instead
  of powering off, so `virsh domstate` stays `running` as boot-from-disk
  evidence.
- **sushy quirk (the REBOOT NOTE)**: sushy-tools 2.2.0 ignores
  `BootSourceOverrideEnabled=Once` and edits only the *persistent* libvirt
  XML, so an in-place reboot would boot the ISO again. The node is defined
  with `on_reboot=destroy`; the agent's reboot parks it off and the script
  performs eject → boot=disk → power-on, the sequence the real action engine
  drives. `prospect.reboot_delay` is the contract's window for doing this
  in-flight on real BMCs.
- The status-report JSONL (`state/provision-status.jsonl`) and marker log are
  kept in `state/` for post-run inspection; the summary prints the full
  recorded sequence.

## Ubuntu "ssh-in-the-server" demo

`ubuntu-demo.sh` is the real-OS counterpart to `fleet-e2e.sh`: the same
server-driven discovery → auto-inspect → rule → provision loop, but the image
is **Ubuntu Cloud** (not the tiny `seedboot` ramdisk) and the end state is a
node you can SSH into. It's a fork of `fleet-e2e.sh`, so the same one-scan
trigger, reconciler, and 2-worker engine drive everything.

```console
$ nix develop --command hack/e2e/ubuntu-demo.sh
# ... scan → inspect → provision Ubuntu on both nodes ...
# >>> Ubuntu nodes provisioned. SSH in with:
# >>>   ssh -p 2222 ubuntu@localhost   (password: prospect)
# >>>   ssh -p 2223 ubuntu@localhost   (password: prospect)
# Ctrl-C tears down prospectd + the image server + the lab
```

What's different from `fleet-e2e.sh`:

- **Disk/RAM**: nodes come up with 6 GiB disks and 2 GiB RAM (Ubuntu's raw
  image is ~2.5 GiB and cloud-init needs more than the ramdisk's 1 GiB).
  `up.sh`'s disk size is now env-overridable via `PROSPECT_E2E_DISK_GIB`
  (default `1`, so `fleet-e2e.sh`/`inspect-e2e.sh` are unchanged).
- **SSH `hostfwd`**: each node gets `127.0.0.1:2222+i-1 → guest:22` via a
  `qemu:commandline` slirp netdev with `hostfwd`. The script redefines each
  node's XML to swap the libvirt `<interface>` for that netdev. The NIC stays
  on slirp's isolated `10.0.2.0/24` (so `10.0.2.2` → host `127.0.0.1` still
  works for the ramdisk agent + image server) — `<portForward>` was avoided
  because it needs the `passt` backend, which bridges the guest onto the
  host's real LAN and breaks that model. The raw `virtio-net-pci` is added
  outside libvirt's PCI allocator, so it's pinned to `pcie.0` slot `0x0a` to
  avoid colliding with the `pcie-root-port` libvirt adds for the cdrom/disk
  (an unpinned device landed on the same slot and failed power-on with
  "PCI: slot 1 function 0 not available for pcie-root-port").
- **Image prep (cached)**: Ubuntu publishes only qcow2, so the script
  downloads `ubuntu-24.04-server-cloudimg-amd64.img`, converts it
  `qcow2 → raw` (`qemu-img convert`), hashes the **uncompressed** raw (this is
  `image_sha256` — the agent hashes the decompressed stream), `zstd -19`s it,
  and serves it on `10.0.2.2` via `python3 -m http.server`, exactly like
  `fleet-e2e.sh` serves its image. Artifacts cache under `hack/e2e/cache/`
  (persistent — `down.sh` wipes `state/` but never `cache/`), keyed by image
  basename, so re-runs skip the ~600 MB download + 2.5 GB convert and an
  overridden `PROSPECT_UBUNTU_IMAGE` caches alongside the default instead of
  clobbering it. Override the location with `PROSPECT_E2E_CACHE_DIR`.
- **Profile `seed_user_data`**: a `#cloud-config` that sets the `ubuntu` user's
  password and enables `ssh_pwauth`, so first boot is password-SSHable. The
  engine still adds `meta-data` itself (`internal/actions/seed.go`).

Env knobs (all optional):

| env var                       | default        | meaning                              |
|-------------------------------|----------------|--------------------------------------|
| `PROSPECT_UBUNTU_NODES`        | `2`            | nodes to provision                    |
| `PROSPECT_E2E_DISK_GIB`       | `6`            | per-node disk size (GiB)             |
| `PROSPECT_UBUNTU_MEM_KIB`      | `2097152`      | per-node RAM (KiB; 2 GiB)             |
| `PROSPECT_UBUNTU_SSH_PORT`     | `2222`         | base host ssh port (node i → +i-1)   |
| `PROSPECT_UBUNTU_SSH_USER`     | `ubuntu`       | ssh user                              |
| `PROSPECT_UBUNTU_SSH_PASS`     | `prospect`     | ssh password (cloud-injected)        |
| `PROSPECT_UBUNTU_IMAGE`        | 24.04 cloudimg | qcow2 URL to provision from           |
| `PROSPECT_E2E_CACHE_DIR`       | `hack/e2e/cache` | persistent image-artifact cache (qcow2/raw/zst/sha); survives `down.sh` |
| `PROSPECT_UBUNTU_INSPECT_TIMEOUT`  | `900`  | seconds: scan → both inspected       |
| `PROSPECT_UBUNTU_PROVISION_TIMEOUT`| `2400` | seconds: rule → both provisioned    |
| `PROSPECT_UBUNTU_BOOT_TIMEOUT`     | `300`  | seconds: provisioned → sshable       |

Notes / caveats:

- **Slow first run** (~30–45 min): ~600 MB download + 2.5 GB qcow2→raw + zstd,
  then imaging ~2.5 GB through a TCG ramdisk on each of 2 nodes. Re-runs are
  fast (image is cached). All timeouts env-overridable.
- **Password auth is intentionally insecure** (`prospect`); the lab runs with
  `--auth=disabled` on loopback only. Not for any real network.
- The ssh auto-probe needs `sshpass` on PATH; without it the script prints the
  one-liners and skips the probe (you ssh in manually).
