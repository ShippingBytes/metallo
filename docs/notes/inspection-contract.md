# Phase 2 contract — inspection manifest ingestion (v1)

Fixed interface between the ramdisk agent (in-guest) and the server. Both sides
implement exactly this; changes require editing this doc first.

## Endpoint

`POST {server}/api/v1/inspections` — no auth in this spike (lab-only; a
one-time inspection token is a known TODO before any real deployment).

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
- `404 {"error": "unknown system_uuid"}` — manifest from a host we've never
  discovered; not stored.
- `400` malformed / wrong schema_version.

## In-guest server discovery

The ramdisk agent reads the server URL from the kernel cmdline
(`prospect.server=http://10.0.2.2:PORT`), baked into the ISO's bootloader
config at build time. (10.0.2.2 = host as seen from QEMU user-mode/slirp nets.)
