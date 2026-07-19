// Package rules implements PlacementRule evaluation: CEL selectors over
// facts and labels, priority-ordered matching against every "available"
// host, ties parked as "ambiguous" (never resolved randomly), per-host
// DesiredState pins always winning over rule matches, and dry-run diffs
// before a rule change is allowed to reprovision hosts.
//
// See docs/02-architecture.md §2 ("Facts, labels, and placement rules" —
// fleet-level orchestration) and docs/04-build-vs-reuse.md §5 item 3
// (PlacementRule engine is build day-1 product code) and §8 (cel-go as the
// selector language).
//
// # Types: reuse over duplication
//
// HostInput.Facts is internal/inventory.Facts directly rather than a
// second, neutral copy — inventory.Facts already *is* the neutral,
// JSON-tagged shape fixed by docs/notes/inspection-contract.md, and
// internal/inventory does not import this package, so there's no cycle.
// Labels and pin state aren't facts concepts, so HostInput carries them
// separately as a plain map[string]string and a bool.
//
// # CEL vocabulary
//
// Two variables are in scope for every selector:
//
//   - facts  — the host's inventory.Facts, field names and nesting matching
//     docs/notes/inspection-contract.md exactly:
//     facts.system.{manufacturer,product,serial}
//     facts.cpu.{arch,model,sockets,cores,threads}
//     facts.memory.total_bytes
//     facts.disks[].{name,model,serial,size_bytes,rotational,smart_ok}
//     facts.nics[].{name,mac,lldp.{chassis,port}}   (lldp absent if no neighbor heard)
//     facts.pci_gpus[].{vendor_id,device_id,description}
//   - labels — map<string,string>, freeform + a small set of facts-derived
//     labels (vendor, arch, mac-oui per docs/02 §2); this package doesn't
//     compute the derivation, it just evaluates against whatever labels the
//     caller supplies on HostInput.
//
// Plus two helper function families CEL has no literal syntax for:
//
//   - oui(mac string) string — the MAC's IEEE OUI, uppercased and
//     colon-separated (e.g. oui("4c:bb:47:aa:bb:cc") == "4C:BB:47"). A
//     malformed argument is a CEL runtime error, which surfaces as a
//     per-rule warning (see Decision.Warnings) rather than a match.
//   - KiB(n)/MiB(n)/GiB(n)/TiB(n) int -> int — byte-count multiplication,
//     since CEL has no unit-suffix numeric literals.
//
// # Deviations from docs/02-architecture.md §2's illustrative examples
//
// The architecture doc's selector examples are shorthand, not literal CEL —
// this package's tests (TestDocsExamples_*) pin down the real syntax so a
// future docs pass can sync them:
//
//		doc:  facts.nic.exists(n, n.oui in ["4C:BB:47", "44:49:C0", "74:25:54"])
//		          && facts.cpu.arch == "arm64"
//		real: facts.nics.exists(n, oui(n.mac) in ["4C:BB:47", "44:49:C0", "74:25:54"])
//		          && facts.cpu.arch == "arm64"
//
//	  - "nic" -> "nics": the inspection contract's field is plural (a list).
//	  - "n.oui" -> "oui(n.mac)": the manifest carries a MAC, not a
//	    pre-computed OUI; oui() derives it. (A future option: have the
//	    converter pre-populate a synthetic n.oui field so selectors can use
//	    n.oui directly — deferred since oui(n.mac) is no less expressive and
//	    keeps `facts` an unmodified passthrough of the wire contract.)
//
//		doc:  facts.cpu.vendor == "intel" && facts.mem.bytes >= 1Ti
//		real: labels["vendor"] == "intel" && facts.memory.total_bytes >= TiB(1)
//
//	  - "facts.cpu.vendor" doesn't exist: inventory.CPUFacts has arch/model/
//	    sockets/cores/threads but no separate vendor field today. The closest
//	    facts-only signal is facts.cpu.model.contains("Intel"), but the
//	    architecturally "correct" answer per docs/02 §2 itself is that vendor
//	    is an auto-derived *label*, not a fact selector — hence
//	    labels["vendor"] here. Flag for a future inventory/docs sync: either
//	    add CPUFacts.Vendor to the inspection contract, or update docs/02 §2's
//	    example to use labels.vendor consistently with the rest of that
//	    section.
//	  - "facts.mem.bytes" -> "facts.memory.total_bytes": matches the
//	    inspection contract's actual field names.
//	  - "1Ti" -> "TiB(1)": CEL has no unit-suffix numeric literals; see the
//	    helper functions above.
package rules
