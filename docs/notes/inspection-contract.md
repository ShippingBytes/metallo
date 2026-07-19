# Phase 2 contract — inspection manifest ingestion (v1)

Fixed interface between the ramdisk agent (in-guest) and the server. Both sides
implement exactly this; changes require editing this doc first.

## Endpoint

`POST {server}/api/v1/inspections` — authenticated by a **single-use
inspection token** in the `X-Prospect-Token` header (Phase 1 security,
docs/02-architecture.md §6). This replaces the earlier "no auth" spike TODO.

- An admin mints a token: `POST /api/v1/inspection-tokens` → `201 {"token":
  "<plaintext>", "expires_at": "RFC3339"}`. The plaintext is returned **once**
  and never again; the server stores only its SHA-256 hash. Default TTL 1h;
  override with `{"ttl_seconds": N}` in the request body.
- The token is baked into the inspection ISO's kernel cmdline as
  `prospect.token=<plaintext>` (ramdisk/build-iso.sh); the ramdisk agent
  (`prospect-inspect`) reads it alongside `prospect.server=` and sends it as
  `X-Prospect-Token` when POSTing the manifest.
- The server validates it: **valid + unexpired + unused** → proceed and mark it
  used (single-use, atomic); otherwise **`401`**. A missing header is also
  `401`. The check is independent of OIDC — the ramdisk carries no user
  identity — and the successful call is audited under the token's creator.
- Under `--auth=disabled` the token check is skipped (lab escape hatch), like
  the rest of the API.

## Request body

```json
{
  "schema_version": 1,
  "system_uuid": "<lowercase, from /sys/class/dmi/id/product_uuid>",
  "collected_at": "RFC3339",
  "facts": {
    "system": {"manufacturer": "", "product": "", "serial": ""},
    "cpu": {"arch": "", "model": "", "sockets": 0, "cores": 0, "threads": 0},
    "memory": {"total_bytes": 0},
    "disks": [{"name": "", "model": "", "serial": "", "size_bytes": 0,
               "rotational": false, "smart_ok": null}],
    "nics": [{"name": "", "mac": "",
              "lldp": {"chassis": "", "port": ""}}],
    "pci_gpus": [{"vendor_id": "", "device_id": "", "description": ""}]
  }
}
```

Optional fields: `smart_ok` (null when SMART unavailable, e.g. virtio),
`lldp` (omit when no neighbor heard), `pci_gpus` (omit when none). Everything
else present, empty-string/zero when unknown. Field naming stays aligned with
Redfish/DMTF terms where they exist (docs/04 §3).

## Matching & response

- Server matches `lower(system_uuid)` against `lower(hosts.system_id)` —
  in the sushy lab the Redfish System id IS the libvirt domain UUID, which QEMU
  exposes as the guest's SMBIOS product UUID, so the loop closes.
- `202 {"snapshot_id": "..."}` — stored as a new versioned row in
  `hardware_snapshots`; host state `discovered` → `inspected`; summary facts
  denormalized onto the host row.
- `401 {"error": "..."}` — missing, invalid, expired, or already-used
  inspection token. Checked before the body is processed.
- `404 {"error": "unknown system_uuid"}` — manifest from a host we've never
  discovered; not stored.
- `400` malformed / wrong schema_version.

## In-guest server discovery

The ramdisk agent reads the server URL from the kernel cmdline
(`prospect.server=http://10.0.2.2:PORT`), baked into the ISO's bootloader
config at build time. (10.0.2.2 = host as seen from QEMU user-mode/slirp nets.)
The inspection token travels the same way (`prospect.token=<plaintext>`).
