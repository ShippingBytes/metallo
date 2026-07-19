# Phase 3 contract — provisioning ramdisk (draft v1)

Status: DRAFT — the ramdisk half is implemented (`cmd/prospect-inspect`,
provision mode) and proven against the e2e stub
(`hack/e2e/provision-e2e.sh`); the server half (reconciler/action engine)
is a later wave and must implement exactly what is written here. Changes
require editing this doc first. Companion: `inspection-contract.md` (Phase 2),
docs/02-architecture.md §4.

## One agent, two modes

The same ramdisk binary (`cmd/prospect-inspect`, booted as `/init`) handles
inspection **and** provisioning — one image to build, sign and trust
(docs/02 §3). The mode is selected on the kernel cmdline:

| cmdline key             | required | meaning |
|-------------------------|----------|---------|
| `prospect.mode`         | no       | `inspect` (default — full backward compat with Phase 2) or `provision` |
| `prospect.server`       | yes      | control-plane base URL (`http://10.0.2.2:PORT` in the lab); relative URLs below resolve against it |
| `prospect.token`        | no       | single-use token, sent as `X-Prospect-Token` on every POST (same mechanism as inspection tokens) |
| `prospect.image`        | provision | URL of the **zstd-compressed RAW disk image** (absolute, or path resolved against `prospect.server`) |
| `prospect.image_sha256` | provision | hex SHA-256 of the **uncompressed** image bytes; the agent verifies while writing and aborts on mismatch |
| `prospect.seed`         | no       | URL of a **tar archive** carrying the cloud-init NoCloud seed: `user-data` and `meta-data` at the archive root (any additional root-level regular file, e.g. `network-config`, is copied through) |
| `prospect.report`       | provision | URL (absolute or path against `prospect.server`) receiving status-report POSTs |
| `prospect.reboot_delay` | no       | seconds to wait between reporting `success` and rebooting (default 3) — the control plane's window to revert boot config on BMCs that do not auto-clear a one-shot override |

All URLs are fetched from inside the guest, so they must be reachable on the
provisioning network (in the QEMU/slirp lab: `10.0.2.2`).

## Provisioning flow (in-guest)

1. **Target disk selection** — deterministic: the **largest** non-removable,
   writable, whole block device wins; ties break by device name. Optical
   (`sr*` — the boot ISO itself), `loop`, `ram`, `zram`, `fd`, `dm-*`, `md*`
   are never candidates. Every candidate and the final choice are logged to
   the console, and the choice is echoed in every status report
   (`target_disk`).
2. **Image write** — the agent streams `prospect.image` over HTTP, decompresses
   zstd on the fly, and writes the decompressed bytes directly to the target
   block device while hashing them (single pass, no temp storage). The
   SHA-256 of the decompressed stream must equal `prospect.image_sha256`
   (case-insensitive hex) — on mismatch the run **fails**; the disk is
   considered scrap (it holds a torn image) and the host is left powered off
   for operator attention.
3. **Partition rescan** — `BLKRRPART` ioctl so the kernel sees the image's
   partitions (and later the appended seed partition).
4. **NoCloud seed partition** — when `prospect.seed` is set, the agent
   downloads the tar and **appends a FAT32 partition labeled `CIDATA`**
   (16 MiB, GPT type Microsoft basic data, partition name `CIDATA`) in free
   space after the image's last partition, carrying the seed files. This is
   the classic NoCloud pattern: cloud-init (and the e2e's `seedboot` shim)
   finds a vfat filesystem whose volume label is `CIDATA` containing
   `user-data`/`meta-data` and applies them on first boot. No mounting of, or
   assumptions about, the image's own root filesystem — the image stays a
   digest-verified opaque artifact.
   - While appending, the agent rewrites the GPT for the **whole disk**
     (fresh header geometry, all image partitions preserved byte-identical in
     place, secondary header relocated to the true end of disk) — raw images
     are built for a nominal size and their backup GPT otherwise lands
     mid-disk. Same effect as `sgdisk -e`.
   - The partition and its FAT32 filesystem are authored in pure Go
     (go-diskfs, MIT) — the ramdisk carries no shell tools.
5. **Report + reboot** — the agent reports `success`, waits
   `prospect.reboot_delay` seconds, then **reboots** (`LINUX_REBOOT_CMD_RESTART`
   — not poweroff; poweroff is the *failure* signal). With the boot override
   set one-shot by the control plane, the next boot lands on the freshly
   imaged disk.
   - **Quirk (measured, sushy-tools 2.2.0):** sushy ignores
     `BootSourceOverrideEnabled=Once` — the override is continuous, and its
     boot-config/eject changes touch only the *persistent* libvirt XML, never
     the live domain. A seamless in-place reboot in that lab would boot the
     ISO again. The control plane must therefore treat the `success` report
     as its cue to eject media and set boot-to-disk before the next power-on;
     `prospect.reboot_delay` is its window. The e2e lab additionally defines
     the node with `on_reboot=destroy` so the agent's reboot parks the domain
     off and the (scripted) control plane performs eject → boot=disk → power
     on — the same sequence the real action engine will drive.

Any step failure → a `failure` report with the step name and error detail,
then **power off** (never a silent retry/boot loop — docs/02 §4; bounded
retries are the server-side action engine's job).

## Status reports

`POST {prospect.report}` with `Content-Type: application/json` and
`X-Prospect-Token` when a token is present. One `start`, zero or more `step`,
then exactly one terminal `success` or `failure`:

```json
{
  "schema_version": 1,
  "system_uuid": "<lowercase, from /sys/class/dmi/id/product_uuid>",
  "phase": "start | step | success | failure",
  "step": "select-disk | write-image | verify-sha256 | partprobe | seed-cidata",
  "message": "human-readable progress detail",
  "error": "failure detail (phase=failure only)",
  "target_disk": "/dev/sda",
  "image_sha256": "<verified hex digest, once computed>",
  "bytes_written": 268435456,
  "timestamp": "RFC3339"
}
```

- `step` is set for `phase=step`; on `failure` it names the failed step.
- `target_disk`, `image_sha256`, `bytes_written` accumulate: present on every
  report from the moment they are known (`omitempty` before that).
- Reports are **best-effort**: an unreachable report endpoint never aborts
  provisioning (each POST retries 3× then moves on). The terminal report is
  still attempted; the control plane must treat power behavior (reboot vs
  poweroff) as the authoritative outcome when reports are lost.
- Responses: any 2xx = accepted. The agent ignores the body today; a future
  revision may carry control-plane instructions (e.g. hold before reboot).
- The e2e stub (`hack/e2e/provision_stub.py`) records the sequence verbatim
  (JSONL) and enforces the token header; the real receiver
  (`POST /api/v1/provisions/…` on the action engine) implements this schema.

## Explicitly out of scope for this spike

Disk layout beyond "image owns the disk" (partitioning plans, mdraid),
netplan/bond rendering, kexec fast path, OCI-registry image sources
(plain HTTP here; ORAS per docs/02 §4b later), SSH-reachability verification
(the e2e proves first-boot via the seed's marker instead), server-side
Action/state machine.
