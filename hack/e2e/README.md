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
