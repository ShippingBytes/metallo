# Phase 0 note — bmclib vs gofish-direct (adopt/reject)

Status: Phase 0 spike finding, 2026-07-18. Evaluated against the hardware-free
sushy-tools lab (`hack/e2e/up.sh 3`): one HTTP Redfish endpoint at
`127.0.0.1:8000`, basic auth, **3 ComputerSystems behind one service root**.
This is the aggregator shape the architecture calls out (docs/02 §3): a real
BMC is one system per endpoint, an aggregator (and this lab) is many.

Libraries: `github.com/bmc-toolbox/bmclib/v2 v2.3.5` (Apache-2.0),
`github.com/stmcginnis/gofish` (BSD-3). Both exercised in code:
`internal/bmc/gofish.go` (the scanner's data path) and
`internal/bmc/bmclib_eval.go` (`EvaluateBMClib`, runnable via
`prospectd scan --bmclib`).

> **Post-verdict (same day):** the bmclib dependency was removed from the tree
> after the evaluation — beyond the verdict below, it also pulled MPL-2.0
> transitive deps (hashicorp errwrap/go-multierror) that trip the license gate
> (docs/04 §2 lists MPL as case-by-case, and a rejected dep doesn't earn the
> case), and its gofish v0.20 pin blocked gofish upgrades. The runnable
> evaluation code (`bmclib_eval.go` + `scan --bmclib`) is preserved at commit
> `776b0fe` — check it out to reproduce, or to restart the action-path
> evaluation on real hardware in Phase 2.

## TL;DR verdict

- **Discovery scanner data path → gofish-direct. Reject bmclib here.** bmclib's
  model is *host == one BMC == one system*; it cannot express endpoint→[]System
  and breaks on a multi-system endpoint. gofish-direct enumerated all 3 systems
  with full vendor/model/serial/power/health + BMC firmware.
- **Keep bmclib on the roadmap for per-host *actions* (Phase 2+).** Its value is
  vendor-quirk coverage for power/boot-override/virtual-media/firmware against
  real iDRAC/iLO/XCC — not inventory sweeps. This matches the architecture's
  stated split (docs/02 §5/§8, docs/04 §3): *bmclib foundation + gofish used
  directly for the inventory walks bmclib doesn't cover*. Phase 0 confirms the
  discovery walk is exactly one of those.
- The `internal/bmc` seam is structured so bmclib can back the action methods
  (Power/VirtualMedia/BootNext) per selected system later without touching the
  discovery path.

## Version friction (found first, before any behavior)

- **bmclib v2.3.5 pins gofish v0.20.0.** gofish's current line (v0.21+, we
  tried v0.23.0) **restructured its packages** — the old `gofish/redfish` and
  `gofish/common` import paths are gone, moved under `schemas/`. bmclib imports
  the old paths, so `bmclib@v2.3.5 + gofish@v0.23.0` **does not compile**
  (`cannot find module providing package github.com/stmcginnis/gofish/redfish`).
- Consequence: adopting bmclib **pins us to gofish v0.20.0** for direct use too
  (one gofish version in the module). We aligned on v0.20.0. This is a real
  stewardship coupling to log against the docs/04 §6 risk: bmclib lags gofish
  releases and drags our gofish version with it.
- bmclib also pulls a **heavy transitive tree** for a discovery tool: otel,
  IPMI (`iamt`), SOAP/XML vendor libs, `satori/go.uuid`, `ghodss/yaml`, etc.

## What bmclib needed to even reach sushy (workarounds, all required)

Verbatim from `prospectd scan --targets 127.0.0.1:8000 --cred admin:prospect0 --bmclib`:

1. **HTTP scheme.** bmclib's redfish wrapper defaults *every* host to `https`
   and exposes **no scheme option**. Reaching sushy's plain-HTTP endpoint means
   smuggling the scheme into the host string (`http://127.0.0.1`) and passing
   the port separately via `WithRedfishPort("8000")`.
2. **Basic auth.** sushy rejects Redfish session creation (its ServiceRoot
   advertises no `Links.Sessions`; a session POST returns 401). bmclib's default
   is token/session auth, so it fails unless you force
   `WithRedfishUseBasicAuth(true)`.
3. **Provider-probe bounding.** `Open` runs compatibility probes across *all*
   registered providers (redfish, ipmitool, vendor APIs, Intel AMT). On a
   Redfish-only host that is pure noise/latency; needs `WithPerProviderTimeout`
   to stay bounded.

## What bmclib did once open (the disqualifier for discovery)

With all workarounds applied, `cl.Open()` **succeeded**, but:

- `GetPowerState()` **failed**:
  `provider: gofish: no matching redfish system found for system:` — with 3
  systems and no `WithRedfishSystemName`, bmclib can't pick one and errors.
- `Inventory()` returned an **effectively empty** `common.Device`
  (`{"id":""}` — vendor/model/serial all blank) for the same reason.

So against the exact shape discovery must handle, bmclib returns nothing usable.
You'd have to (a) enumerate systems yourself (gofish) to learn the system names,
then (b) re-open bmclib once per system with `WithRedfishSystemName`. That is
strictly more work than just walking with gofish, and throws away bmclib's only
selling point (it isn't doing vendor-quirk resolution on sushy anyway).

## What gofish-direct did (the scanner's actual path)

One authenticated walk per endpoint enumerated **all 3 systems** with real data
(vendor `Sushy Emulator`, model `3500RX` and serial `437XR1138R2` picked up from
Chassis, power `Off`, health `OK`, BMC firmware `1.00` from the managing
Manager). gofish frictions encountered, all minor and worked around in
`internal/bmc/gofish.go`:

- **No `ComputerSystem.Chassis()` accessor** in v0.20.0. sushy leaves
  System.Model/SerialNumber empty and carries them on the Chassis; without a
  typed system→chassis link accessor we can only reliably attribute chassis
  model/serial when the endpoint has exactly one chassis (true for one-system
  BMCs and this lab). Noted per-endpoint. On real hardware System.Model/Serial
  are usually populated, so the fallback is a lab nicety, not load-bearing.
- **Session auth vs sushy.** gofish defaults to session auth; sushy has none.
  We try a session and transparently fall back to HTTP basic auth, recording the
  fallback as a scan note (docs/02 §6 prefers sessions on real BMCs, so we keep
  session-first).
- **Bad-credential detection is deferred.** Because ServiceRoot is
  unauthenticated, a wrong credential only surfaces as a 401 at the first
  protected walk (Systems). The credential ladder treats a 401 at enumeration as
  a clean "try next credential", not an endpoint fault.

## Exit-criteria answer (docs/03 Phase 0: "go/no-go on bmclib as the quirks foundation")

- **Go — but only for its intended job.** Keep bmclib as the **actions/quirks**
  foundation for per-host power/boot/virtual-media/firmware in Phase 2+, where
  its vendor-driver breadth is the whole point (and where a real BMC is one
  system, so the model fits). Re-validate those code paths against **real**
  iDRAC/iLO/XCC/Supermicro on the hardware bench before locking in — sushy
  exercises none of bmclib's vendor quirks.
- **No — for the discovery scanner.** The OOB discovery walk is gofish-direct.
  This is a build-day-1 product component (docs/04 §5 item 1) and bmclib
  actively fights its endpoint→[]System model.
- **Watch item (docs/04 §6):** bmclib pins gofish and lags its releases. Budget
  for either living on the old gofish line or maintaining a light fork if the
  gofish package restructure keeps diverging. Virtual-media reliability — the
  other Phase 0 risk (docs/02 §10) — is **not** answered here; sushy's vmedia
  support must be measured separately and, more importantly, on real firmware.
