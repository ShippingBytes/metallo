# Profile seed templates

A profile's `seed_user_data` is a [cloud-init](https://cloud-init.io/)
user-data document rendered per host at provision time by
`internal/actions/seed.go`. It is a Go `text/template` evaluated against the
host being provisioned, then packaged into a NoCloud seed tar
(`user-data` + `meta-data`) the provisioning ramdisk fetches.

The source of truth for this page is `internal/actions/seed.go`:
`SeedHost` (the `.Host` field list), `RenderSeedUserData` (the
`missingkey=error` rendering), `PackageSeedTar` (the NoCloud format), and
`ValidateSeedTemplate` (the write-time parse check).

## Template context: `{{.Host.*}}`

The root template context is `{{.Host}}` — a `SeedHost` struct with the
host's identity and headline facts flattened to plain strings (templates
should never deal in nil pointers). Empty fields render as the empty
string.

| field                  | type               | source                                   |
|------------------------|--------------------|------------------------------------------|
| `.Host.ID`             | `string`           | host UUID                                |
| `.Host.Endpoint`       | `string`           | BMC endpoint URL                         |
| `.Host.SystemID`        | `string`           | Redfish System id                        |
| `.Host.Vendor`         | `string`           | `hosts.vendor` (deref'd; "" if NULL)    |
| `.Host.Model`          | `string`           | `hosts.model`   (deref'd; "" if NULL)    |
| `.Host.Serial`         | `string`           | `hosts.serial` (deref'd; "" if NULL)    |
| `.Host.CPUArch`        | `string`           | `hosts.cpu_arch` (deref'd; "" if NULL)   |
| `.Host.CPUModel`       | `string`           | `hosts.cpu_model` (deref'd; "" if NULL)  |
| `.Host.Labels`         | `map[string]string`| host labels (never nil; `{}` if none)    |

Labels are a map, so template-access a single key as
`{{.Host.Labels.vendor}}` or `{{index .Host.Labels "rack"}}`.

## `missingkey=error` — typos fail loudly

Templates are parsed and executed with `missingkey=error`. A typo'd field
name (e.g. `{{.Host.Serail}}`) fails the provision action at render time
rather than provisioning a host with silently-empty config. Execution errors
(unknown keys) can only surface per host at provision time; the write-time
check (`ValidateSeedTemplate`) only verifies the template *parses*.

## Complete example

```yaml
#cloud-config
hostname: node-{{.Host.Serial}}
# {{.Host.Vendor}} {{.Host.Model}} ({{.Host.CPUArch}}) provisioned by Prospect.
write_files:
  - path: /etc/prospect-host
    content: |
      id={{.Host.ID}}
      endpoint={{.Host.Endpoint}}
      system_id={{.Host.SystemID}}
      cpu={{.Host.CPUModel}}
      rack={{index .Host.Labels "rack"}}
runcmd:
  - echo "provisioned on $(date -u +%FT%TZ)" >> /etc/prospect-host
```

## NoCloud seed packaging

`PackageSeedTar` builds the seed the provisioning contract expects:
`user-data` and `meta-data` as regular files at the archive root. The
`meta-data` file carries a stable instance-id derived from the host id:

```
instance-id: prospect-<host-id>
```

cloud-init therefore treats a reprovision as a fresh instance boot per
profile write.

## Profile image requirements

A profile carries two image fields the provisioning ramdisk validates
before writing to disk:

| field          | requirement                                                                 |
|----------------|-----------------------------------------------------------------------------|
| `image_url`   | URL of a **zstd-compressed raw disk image** (e.g. `…/ubuntu-24.04.raw.zst`). |
| `image_sha256` | SHA-256 of the **UNCOMPRESSED** image, 64 lowercase hex characters.        |

The ramdisk decompresses the zstd stream to disk and verifies the SHA-256
against the uncompressed bytes. A hash of the compressed artifact will not
match.