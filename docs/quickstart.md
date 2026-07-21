# Quickstart

Stand up `prospectd`, log in, discover a fleet, inspect one host, and read
its facts back — with authentication on the whole time. This is the Phase 1
exit criterion (docs/03-roadmap.md): a third party should get through this
in under an hour.

Every command below is copy-pasteable and was run start-to-finish against a
fresh checkout to write this doc.

## Prerequisites

- **Nix with flakes** (recommended path, used below): any Nix >=2.4. If
  `nix flake show` errors with "experimental feature 'flakes' is disabled",
  either add `experimental-features = nix-command flakes` to `nix.conf`, or
  pass it per-invocation: `nix develop --extra-experimental-features 'nix-command flakes'`.
  `direnv allow` (an `.envrc` is already in the repo, `use flake`) also works
  and saves retyping `nix develop`.
- **No Nix?** You need, on `PATH`, roughly what `flake.nix`'s devShell
  provides: Go 1.26+ (matches `go.mod`'s `go 1.26.0` directive), PostgreSQL 16
  client+server binaries (`initdb`,
  `pg_ctl`, `psql`, `createdb`), and — only if you want the OIDC login path —
  a `dex` binary (github.com/dexidp/dex) and Python 3 with `bcrypt` (dex.sh
  uses it to hash the lab passwords). The hardware-free virtual lab
  (`hack/e2e/up.sh`) additionally needs `qemu`, `libvirt` (session mode,
  rootless), and `sushy-tools`, which `flake.nix` builds for you — without
  Nix, skip that section and scan a real BMC's Redfish endpoint instead.
- A Postgres you can create a database in. The commands below use the
  repo's own throwaway instance (`hack/dev/postgres.sh`) so you don't need
  one already running.

## 1. Clone and enter the dev shell

```console
$ git clone <repo-url> prospect && cd prospect
$ nix develop
```

(Or `direnv allow` once, and your shell auto-loads it from then on.)

Everything below assumes you're inside this shell — it's what puts `go`,
`psql`, `dex`, `qemu`, etc. on `PATH`.

## 2. Start Postgres and the local OIDC issuer

Two throwaway, no-Docker services, both idempotent and both reset by
deleting `hack/dev/state`:

```console
$ hack/dev/postgres.sh start
>>> ready: postgres://127.0.0.1:5433/prospect?sslmode=disable

$ hack/dev/dex.sh start
>>> [dex] ready: http://127.0.0.1:5556 (client=prospect-ui, users=admin@prospect.lab/viewer@prospect.lab)
```

`hack/dev/dex.sh` seeds two static lab users so you can log in without
standing up a real identity provider:

| user                  | password           | role   |
|-----------------------|--------------------|--------|
| `admin@prospect.lab`  | `prospect-admin`   | admin  |
| `viewer@prospect.lab` | `prospect-viewer`  | viewer |

## 3. Build and run prospectd, auth enabled

```console
$ go build -o bin/prospectd ./cmd/prospectd
$ go build -o bin/prospectctl ./cmd/prospectctl

$ export PROSPECT_SESSION_KEY="$(head -c32 /dev/urandom | base64)"   # seals UI session cookies
$ export PROSPECT_OIDC_ISSUER="http://127.0.0.1:5556"
$ export PROSPECT_AUTH_ADMIN_EMAIL="admin@prospect.lab"    # dex's local connector emits no
$ export PROSPECT_AUTH_VIEWER_EMAIL="viewer@prospect.lab"  # groups claim, so roles map by email
$ ./bin/prospectd --mode=all --listen 127.0.0.1:8420 --log-level info \
    --bmc-user admin --bmc-pass prospect0 \
    --external-url http://10.0.2.2:8420 --local-url http://127.0.0.1:8420
{"time":"...","level":"INFO","msg":"starting prospectd","mode":"all","listen":"127.0.0.1:8420",...}
{"time":"...","level":"INFO","msg":"observability configured","otlp_endpoint":"(unset: offline)"}
{"time":"...","level":"INFO","msg":"connected to database","dsn":"postgres://127.0.0.1:5433/prospect?sslmode=disable"}
{"time":"...","level":"INFO","msg":"auth configured","enabled":true,"issuer":"http://127.0.0.1:5556","client_id":"prospect-ui"}
{"time":"...","level":"INFO","msg":"http server listening","addr":"127.0.0.1:8420"}
```

Notes on the flags/env used here (all documented in `prospectd --help`,
env names also work as `--flag` equivalents):

- `PROSPECT_DB_URL` defaults to `postgres://127.0.0.1:5433/prospect?sslmode=disable`
  — exactly what `hack/dev/postgres.sh` stood up, so it's omitted above.
- `PROSPECT_SESSION_KEY` is optional but recommended: without it, prospectd
  logs a warning and generates an ephemeral key, which invalidates every
  browser session on restart. Set a stable one for anything beyond a
  five-minute demo.
- `--oidc-redirect-url` defaults to `http://<listen>/callback`
  (`http://127.0.0.1:8420/callback` here), which matches dex's default
  registered redirect URI — no extra flag needed for this walkthrough. If
  you change `--listen`, either pass `--oidc-redirect-url` explicitly or set
  `PROSPECT_DEX_REDIRECT_URIS` before `hack/dev/dex.sh start`.
- `--bmc-user`/`--bmc-pass` are the Redfish credentials the action engine
  uses to drive BMCs — the lab sushy emulator's `admin:prospect0`. (Interim:
  one credential set per server until the BMCCredential sets from
  docs/02-architecture.md §2 land.)
- `--external-url` is the control-plane URL as provisioning **guests** reach
  it, baked into the ramdisk's kernel cmdline. In the QEMU slirp lab the host
  is the guest's `10.0.2.2` gateway, so `http://10.0.2.2:8420`. `--local-url`
  is the URL **BMCs** fetch boot ISOs from — sushy runs on the host, so
  `http://127.0.0.1:8420`. These two differ only because of the lab's
  host/guest networking; on real hardware they're usually the same reachable
  address. Both are required for inspection: without `--external-url` the
  engine refuses to build the ISO (the guest would have nowhere to POST its
  manifest), and a discovered host's auto-inspect then fails stuck in
  `discovered`.
- prospectd must run inside `nix develop` (as above) for inspection to work:
  the engine builds the ramdisk ISO by shelling out to
  `ramdisk/build-iso.sh`, which needs the devShell's `grub-mkrescue`/
  `xorriso` and the `PROSPECT_KERNEL` env the flake exports.

Leave this running; open a second terminal (still inside `nix develop`, or
re-run `nix develop` there too) for everything below.

Liveness check:

```console
$ curl -s http://127.0.0.1:8420/healthz
{"status":"ok","mode":"all","version":"dev"}
```

## 4. Log in at the UI

Visit **http://127.0.0.1:8420/** in a browser. Unauthenticated requests
redirect to `/login`, which sends you through dex's hosted login form — sign
in as `admin@prospect.lab` / `prospect-admin`. You land back on the (empty,
for now) hosts list, now with a session cookie.

## 5. Scan something

**No hardware? Stand up the virtual lab** — N fake BMCs (QEMU VMs behind
`sushy-tools`, a Redfish emulator), no root required:

```console
$ hack/e2e/up.sh 3
>>> rack ready: 3 node(s). Try: hack/e2e/smoke.sh
```

Mint a bearer token for the CLI (dex's OAuth2 **password grant**, so no
browser round-trip is needed for scripts/CI):

```console
$ export PROSPECT_TOKEN="$(curl -sS -X POST http://127.0.0.1:5556/token \
    -d grant_type=password -d username=admin@prospect.lab -d password=prospect-admin \
    -d scope='openid email groups profile' -d client_id=prospect-ui \
  | jq -r '.id_token')"
$ export PROSPECT_SERVER="http://127.0.0.1:8420"
```

Start a discovery scan against the virtual rack's Redfish endpoint and wait
for it to finish:

```console
$ ./bin/prospectctl scans start --targets 127.0.0.1:8000 --cred admin:prospect0 --wait
scan 3c196194-9483-4cb8-8530-0b3ff7c5cc8d started (status=running), waiting for completion...
scan 3c196194: running (endpoints=0 systems=0)
scan 3c196194: completed (endpoints=1 systems=3)
scan 3c196194 finished: completed
```

(Real hardware instead: `--targets 10.10.0.0/24` — or any host[:port] — with
`--cred user:pass` for your BMCs' Redfish credentials, repeatable in
priority order.)

## 6. See hosts

```console
$ ./bin/prospectctl hosts list
ID        ENDPOINT               SYSTEM                                VENDOR          MODEL   SERIAL       POWER  STATE       ARCH  MEM GIB  LAST SEEN
b4f3e626  http://127.0.0.1:8000  13edfb2d-acc0-4b53-9bd9-80e065a81f52  Sushy Emulator  3500RX  437XR1138R2  Off    discovered  -     -        ...
03fb2a87  http://127.0.0.1:8000  1a906679-9540-487e-87bd-93c9893dcafd  Sushy Emulator  3500RX  437XR1138R2  Off    discovered  -     -        ...
4b8eb05d  http://127.0.0.1:8000  1ab3c2bd-6c3b-49b3-86c8-e7a819bf6e1e  Sushy Emulator  3500RX  437XR1138R2  Off    discovered  -     -        ...

3 host(s)
```

Or reload the UI at http://127.0.0.1:8420/ — same three hosts, server-rendered.

## 7. Inspect one host (deep facts)

Discovery gives you vendor/model/serial from Redfish. **Inspection** boots a
tiny in-band ramdisk agent on the host to collect CPU/memory/disk/NIC facts
Redfish doesn't expose. The action engine does the whole dance for you — mints
a single-use inspection token, builds the ramdisk ISO, serves it from
prospectd's own `/boot/` handler, and drives the BMC's virtual-media boot — so
you trigger it with one command and watch the step log. No manual ISO build,
no `python3 -m http.server`, no token juggling.

**a. Give the node enough RAM.** The stock lab node has 256 MiB, too small
for the ramdisk kernel — bump one node to 1 GiB (persists across the
redefine, takes effect next boot since the domain is currently off):

```console
$ virsh -c qemu:///session setmaxmem prospect-node-1 1048576 --config
$ virsh -c qemu:///session setmem prospect-node-1 1048576 --config
```

**b. Trigger the inspection** against the host whose System Id is that
node's UUID — in this lab the Redfish System Id is also the libvirt domain
UUID, so `virsh -c qemu:///session domuuid prospect-node-1` gives you the
value to match against the `SYSTEM` column from `prospectctl hosts list`:

```console
$ ./bin/prospectctl hosts inspect 1ab3c2bd-6c3b-49b3-86c8-e7a819bf6e1e --wait
inspect action 9a3f... started (status=queued), waiting for completion...
inspect 9a3f...: mint-token — inspection token ... (expires ...)
inspect 9a3f...: build-iso — .../inspect-....iso
inspect 9a3f...: publish-iso — http://127.0.0.1:8420/boot/.../boot.iso
inspect 9a3f...: bmc-boot — virtual media inserted, boot override cd (once), powered on
inspect 9a3f...: await-manifest — manifest recorded after 18s
inspect 9a3f...: eject — virtual media ejected
inspect action 9a3f... finished: succeeded
```

`--wait` polls the action to a terminal status and streams the engine's step
log as it appends it; a failed action exits non-zero with the failing step.
Without `--wait` it just enqueues and returns the action id (use
`prospectctl actions get <id>` to watch later). Under the hood this is
`POST /api/v1/hosts/{id}/actions {"type":"inspect"}`, which the reconciler
can also enqueue automatically for freshly discovered hosts (see step 3's
`--external-url`/`--bmc-user` flags — without them auto-inspect fails and
the host stays stuck in `discovered`; recover with this same command).

**c. Facts appear** — the host's state moves from `discovered` to
`inspected`, and CPU/memory/disk/NIC summary facts are attached:

```console
$ ./bin/prospectctl hosts get 4b8eb05d-2fe2-4522-bf98-01a0ff961fa5
ID:               4b8eb05d-2fe2-4522-bf98-01a0ff961fa5
State:            inspected
Vendor:           Sushy Emulator
CPU arch:         amd64
CPU model:        QEMU Virtual CPU version 2.5+
CPU cores:        1
Memory (GiB):     1.0
Disks:            1
NICs:             1
GPUs:             0
Inspected at:     2026-07-19T14:08:10+02:00
```

`hack/e2e/inspect-e2e.sh` is the standalone virtual-media-reliability test:
it builds and serves its own ISO and drives `prospectd inspect` directly
against a stub receiver (no server stack), to measure Redfish vmedia boot
in isolation. It's the reference for the boot mechanism, not the quickstart
flow — the flow above is the one you'll use day to day.

## 8. prospectctl day to day

`prospectctl` is a plain HTTP client with no server-side dependency — point
it at any prospectd:

```console
$ export PROSPECT_SERVER="http://127.0.0.1:8420"
$ export PROSPECT_TOKEN="$(curl -sS -X POST http://127.0.0.1:5556/token \
    -d grant_type=password -d username=admin@prospect.lab -d password=prospect-admin \
    -d scope='openid email groups profile' -d client_id=prospect-ui \
  | jq -r '.id_token')"

$ ./bin/prospectctl hosts list [--json]
$ ./bin/prospectctl hosts get <id> [--snapshots] [--json]
$ ./bin/prospectctl scans list [--json]
$ ./bin/prospectctl scans get <id> [--json]
$ ./bin/prospectctl scans start --targets <CIDR|host:port> [--cred user:pass]... [--wait] [--json]
$ ./bin/prospectctl version
$ ./bin/prospectctl healthz
```

`PROSPECT_TOKEN` is read from the environment only, never a flag, so it
never lands in shell history or `ps`. id_tokens from dex's password grant
are short-lived (re-run the `curl` above when calls start 401ing); a real
IdP's auth-code+PKCE flow is what the browser UI uses and is what you'd
wire a production identity provider to instead.

## 9. Metrics

`/metrics` is mounted on the same listener as the API, unauthenticated:

```console
$ curl -s http://127.0.0.1:8420/metrics | grep ^prospect_
prospect_scans_started_total{...} 1
prospect_scans_completed_total{...} 1
prospect_scan_duration_seconds_bucket{...,status="completed",le="5"} 1
prospect_scan_duration_seconds_sum{...,status="completed"} 3.09
prospect_scan_duration_seconds_count{...,status="completed"} 1
```

`prospect_scans_failed_total` and the `status="failed"` duration series
appear once a scan actually fails. Traces export over OTLP/HTTP when
`OTEL_EXPORTER_OTLP_ENDPOINT` is set (any collector, e.g. an
`otel-collector` sidecar); unset, spans are created and dropped locally —
`/metrics` needs no collector at all.

**Known gap:** `/metrics` has no scrape authentication — fine on a private
network in this phase, not something to expose publicly as-is. Putting a
network policy, mTLS, or a bearer check in front of it is a pre-production
TODO, not yet done.

`prospect_hosts_by_state` (hosts-by-lifecycle-state gauge) is designed
(internal/observability.Providers.RegisterHostsByState) but not yet wired:
it needs a cheap `COUNT(*)...GROUP BY state` query, and `internal/store`
currently only exposes `ListHosts` (a full fetch) — not cheap enough to run
on every scrape. Also a pre-production TODO.

## 10. The fast path: `--auth=disabled`

For a five-second local poke where login isn't the point:

```console
$ ./bin/prospectd --mode=all --auth=disabled
```

Every request is treated as an anonymous admin — inspection tokens are
skipped too. **Lab only** — never run this on a network anyone else can
reach.

## Cleanup

```console
$ hack/e2e/down.sh       # tears down the virtual lab
$ hack/dev/dex.sh stop
$ hack/dev/postgres.sh stop
# or, to reset all local state entirely:
$ rm -rf hack/dev/state hack/e2e/state
```
