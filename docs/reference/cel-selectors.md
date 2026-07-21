# CEL placement selectors

Placement rules use a [CEL](https://github.com/google/cel-spec) (Common
Expression Language) selector to match hosts. CEL is standard, used inside
Kubernetes, and has a native Go implementation (`cel-go`).

The source of truth for the vocabulary on this page is the code:
`internal/rules/env.go` (the `facts`/`labels` variables and helper functions),
`internal/rules/doc.go`, `internal/inventory/inventory.go` (the `Facts`
schema and the auto-derived label keys), and `internal/rules/engine_test.go`
(`TestDocsExamples_*` — the selectors below are pinned to those tests).

## Variables in scope

Every selector is evaluated against two variables.

### `facts` — hardware facts from inspection

A map mirroring the inspection manifest (`internal/inventory.Facts`). Field
names and nesting match `docs/notes/inspection-contract.md` exactly.

```
facts.system.manufacturer   : string
facts.system.product         : string
facts.system.serial          : string

facts.cpu.arch               : string   // e.g. "amd64", "arm64"
facts.cpu.model              : string
facts.cpu.sockets            : int
facts.cpu.cores              : int
facts.cpu.threads            : int

facts.memory.total_bytes     : int      // bytes

facts.disks[]                : list of:
  .name                      : string
  .model                     : string
  .serial                    : string
  .size_bytes                : int
  .rotational                : bool
  .smart_ok                  : bool | null   // null when SMART unavailable (e.g. virtio)

facts.nics[]                 : list of:
  .name                      : string
  .mac                       : string
  .lldp.chassis              : string        // omitted entirely when no LLDP neighbor heard
  .lldp.port                 : string

facts.pci_gpus[]             : list of:
  .vendor_id                 : string
  .device_id                 : string
  .description               : string
```

Integer byte counts are real Go `int64`s (not `float64`), so comparisons
against `int` literals and the byte-unit helpers below behave predictably.

### `labels` — `map<string, string>`

Freeform user labels plus a small set of system-owned, auto-derived labels.
`nil` is normalized to an empty map so `"x" in labels` is simply `false`
(not an error) on a host with no labels.

## Auto-derived label keys

These keys are recomputed from facts on every inspection and always overwrite
whatever value they held before (user labels live under any *other* key and
are preserved across re-inspections):

| key     | source                                |
|---------|---------------------------------------|
| `vendor`| `lower(facts.system.manufacturer)`    |
| `arch`  | `facts.cpu.arch` (as reported)         |
| `model` | `facts.system.product`                |

**`vendor` is a LABEL, not a fact.** `facts.cpu` has `arch`/`model`/`sockets`/
`cores`/`threads` but no `vendor` field. Match vendors with
`labels["vendor"]`, not `facts.cpu.vendor`.

## Helper functions

CEL has no unit-suffix numeric literals and no MAC-OUI primitive, so the
environment declares two helper families:

| signature             | meaning                                                                 |
|-----------------------|-------------------------------------------------------------------------|
| `oui(mac string) string` | The MAC's IEEE OUI — uppercased, colon-separated first three octets, e.g. `oui("4c:bb:47:aa:bb:cc") == "4C:BB:47"`. A malformed argument is a CEL runtime error (the rule is skipped for that host and surfaced as a warning, not a match). |
| `KiB(n int) int`       | `n * 1024`                                                              |
| `MiB(n int) int`      | `n * 1024 * 1024`                                                       |
| `GiB(n int) int`      | `n * 1024 * 1024 * 1024`                                                |
| `TiB(n int) int`      | `n * 1024^4`                                                            |

Use `TiB(1)`, not `1TiB` — there is no `1TiB` literal in CEL.

## Examples

From `internal/rules/engine_test.go` (`TestDocsExamples_*`), increasing
complexity:

```cel
// 1. Match all x86_64 hosts.
facts.cpu.arch == "x86_64"

// 2. Big-memory Intel box. NOTE: vendor is a label, memory uses the TiB() helper.
labels["vendor"] == "intel" && facts.memory.total_bytes >= TiB(1)

// 3. NVIDIA DGX-Spark-class arm64 box identified by NIC MAC OUI.
facts.nics.exists(n, oui(n.mac) in ["4C:BB:47", "44:49:C0", "74:25:54"])
  && facts.cpu.arch == "arm64"

// 4. Hosts with at least one non-rotational (SSD/NVMe) disk of >= 1 TiB.
facts.disks.exists(d, !d.rotational && d.size_bytes >= TiB(1))

// 5. Every NIC reported an LLDP neighbor on a specific chassis.
facts.nics.all(n, has(n.lldp) && n.lldp.chassis == "rack-b12-tor")

// 6. A vendor-label + rack-label combination (freeform user labels).
labels["vendor"] == "amd" && labels["rack"] == "b12" && facts.cpu.sockets >= 2
```

A selector must evaluate to a **bool**. A non-bool selector is rejected at
compile time (rule write) with an error naming the rule.

## Gotchas

- **`vendor` is a label, not a fact.** Use `labels["vendor"]`, never
  `facts.cpu.vendor` (that field does not exist).
- **No unit-suffix literals.** Write `TiB(1)`, not `1TiB`; `GiB(4)`, not `4Gi`.
- **`facts.nics` / `facts.disks` / `facts.pci_gpus` are lists.** Use
  `.exists(...)` / `.all(...)` rather than indexing — `facts.disks[0]` on a
  host with zero disks is a CEL runtime error (the rule is skipped for that
  host and recorded in `Decision.Warnings`).
- **`nics[].lldp` is absent when no neighbor was heard.** Guard with
  `has(n.lldp)` before reading `n.lldp.chassis`.
- **`disks[].smart_ok` can be null** when SMART is unavailable; treat it as
  unknown rather than false.
- **Pinned hosts skip rule evaluation entirely.** A per-host pin (explicit
  DesiredState) always beats rules; `Decision{Kind: Pinned}` is returned
  without evaluating any selector.
- **Ties between disagreeing profiles park the host as `ambiguous`.**
  Highest priority wins; same-priority rules that agree on the profile are
  fine, but same-priority rules that disagree on the profile produce
  `Ambiguous` and provision nothing.