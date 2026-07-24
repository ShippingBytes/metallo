package rules

import (
	"fmt"
	"strings"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"

	"github.com/shippingbytes/metallo/internal/inventory"
)

// newCELEnv builds the CEL environment selectors compile and evaluate
// against. See doc.go for the vocabulary this exposes and how it maps to
// docs/02-architecture.md §2's illustrative examples.
//
// Two variables are declared:
//
//   - facts  — dyn, a map built from inventory.Facts by factsToCEL below.
//     Declared dyn (rather than a fully-typed struct/proto) because facts
//     contains heterogeneous nested lists (disks, nics, pci_gpus) and we'd
//     otherwise need to register proto messages or reflect-based native
//     types with cel-go for no real benefit at this scale — a plain map
//     keeps the mapping from docs/notes/inspection-contract.md to CEL
//     field names a single, obvious, hand-written function (factsToCEL)
//     instead of struct-tag machinery.
//   - labels — map<string, string>, passed through as-is.
//
// Plus helper functions the docs' shorthand (`1Ti`) doesn't have a literal
// for in real CEL: KiB/MiB/GiB/TiB(int) -> int (byte-count multiplication),
// and oui(string) -> string (MAC OUI extraction, for the DGX-Spark-style
// examples).
func newCELEnv() (*cel.Env, error) {
	return cel.NewEnv(
		cel.Variable("facts", cel.DynType),
		cel.Variable("labels", cel.MapType(cel.StringType, cel.StringType)),

		cel.Function("oui",
			cel.Overload("oui_string", []*cel.Type{cel.StringType}, cel.StringType,
				cel.UnaryBinding(ouiOf))),

		byteUnitFunc("KiB", 1<<10),
		byteUnitFunc("MiB", 1<<20),
		byteUnitFunc("GiB", 1<<30),
		byteUnitFunc("TiB", 1<<40),
	)
}

// byteUnitFunc declares a `<name>(int) -> int` CEL function that multiplies
// its argument by mult, giving selectors a way to write byte thresholds
// (e.g. `facts.memory.total_bytes >= TiB(1)`) since CEL has no unit-suffix
// numeric literals (docs/02 §2's `1Ti` is documentation shorthand, not real
// CEL syntax — see doc.go).
func byteUnitFunc(name string, mult int64) cel.EnvOption {
	return cel.Function(name,
		cel.Overload(name+"_int", []*cel.Type{cel.IntType}, cel.IntType,
			cel.UnaryBinding(func(v ref.Val) ref.Val {
				i, ok := v.(types.Int)
				if !ok {
					return types.NewErr("%s: expected int argument, got %s", name, v.Type())
				}
				return types.Int(int64(i) * mult)
			})))
}

// ouiOf implements the `oui(mac string) string` CEL function: the
// uppercased, colon-separated first three octets of a MAC address (its
// IEEE OUI), e.g. "4c:bb:47:aa:bb:cc" -> "4C:BB:47". Returns a CEL error
// (surfaced as a per-rule runtime-error warning, docs.go / doc.go) for a
// malformed argument, rather than panicking or silently matching nothing.
func ouiOf(v ref.Val) ref.Val {
	s, ok := v.(types.String)
	if !ok {
		return types.NewErr("oui: expected string argument, got %s", v.Type())
	}
	o, err := macOUI(string(s))
	if err != nil {
		return types.NewErr("oui: %v", err)
	}
	return types.String(o)
}

func macOUI(mac string) (string, error) {
	sep := ":"
	parts := strings.Split(mac, sep)
	if len(parts) < 3 {
		sep = "-"
		parts = strings.Split(mac, sep)
	}
	if len(parts) < 3 {
		return "", errInvalidMAC(mac)
	}
	for _, p := range parts[:3] {
		if len(p) != 2 {
			return "", errInvalidMAC(mac)
		}
	}
	return strings.ToUpper(strings.Join(parts[:3], ":")), nil
}

func errInvalidMAC(mac string) error {
	return fmt.Errorf("invalid MAC address %q", mac)
}

// factsToCEL converts the typed inventory.Facts into the map[string]any
// shape the `facts` CEL variable is evaluated against, using exact Go
// numeric types (int64 for byte counts and other integer fields) so CEL
// comparisons against int literals and the byte-unit helper functions above
// behave predictably — a hand-rolled mapping is preferred over a JSON
// marshal/unmarshal round trip specifically to avoid unmarshal-to-
// interface{}'s float64-for-all-numbers behavior, which would make
// `facts.memory.total_bytes >= TiB(1)` a cross-type (double vs int)
// comparison.
//
// Field names and nesting mirror docs/notes/inspection-contract.md exactly
// (facts.system, facts.cpu, facts.memory, facts.disks, facts.nics,
// facts.pci_gpus) — see doc.go for the resulting deviation from
// docs/02-architecture.md §2's illustrative `facts.nic`/`facts.mem`
// shorthand.
func factsToCEL(f inventory.Facts) map[string]any {
	disks := make([]any, len(f.Disks))
	for i, d := range f.Disks {
		m := map[string]any{
			"name":       d.Name,
			"model":      d.Model,
			"serial":     d.Serial,
			"size_bytes": int64(d.SizeBytes),
			"rotational": d.Rotational,
		}
		if d.SMARTOK != nil {
			m["smart_ok"] = *d.SMARTOK
		} else {
			m["smart_ok"] = types.NullValue
		}
		disks[i] = m
	}

	nics := make([]any, len(f.NICs))
	for i, n := range f.NICs {
		m := map[string]any{
			"name": n.Name,
			"mac":  n.MAC,
		}
		if n.LLDP != nil {
			m["lldp"] = map[string]any{
				"chassis": n.LLDP.Chassis,
				"port":    n.LLDP.Port,
			}
		}
		nics[i] = m
	}

	gpus := make([]any, len(f.PCIGPUs))
	for i, g := range f.PCIGPUs {
		gpus[i] = map[string]any{
			"vendor_id":   g.VendorID,
			"device_id":   g.DeviceID,
			"description": g.Description,
		}
	}

	return map[string]any{
		"system": map[string]any{
			"manufacturer": f.System.Manufacturer,
			"product":      f.System.Product,
			"serial":       f.System.Serial,
		},
		"cpu": map[string]any{
			"arch":    f.CPU.Arch,
			"model":   f.CPU.Model,
			"sockets": int64(f.CPU.Sockets),
			"cores":   int64(f.CPU.Cores),
			"threads": int64(f.CPU.Threads),
		},
		"memory": map[string]any{
			"total_bytes": int64(f.Memory.TotalBytes),
		},
		"disks":    disks,
		"nics":     nics,
		"pci_gpus": gpus,
	}
}

// labelsToCEL converts a nil-safe labels map to the shape the `labels` CEL
// variable expects (a non-nil map avoids "no such key" surprises on a host
// with zero labels — `"x" in labels` should just be false, not an error).
func labelsToCEL(labels map[string]string) map[string]string {
	if labels == nil {
		return map[string]string{}
	}
	return labels
}
