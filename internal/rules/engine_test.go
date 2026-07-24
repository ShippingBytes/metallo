package rules

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shippingbytes/metallo/internal/inventory"
)

// --- fixtures -----------------------------------------------------------

// dgxSparkHost is shaped like the docs/02-architecture.md §2 example: an
// arm64 box whose NIC MAC falls in the DGX-Spark OUI list.
func dgxSparkHost() HostInput {
	return HostInput{
		Facts: inventory.Facts{
			System: inventory.SystemFacts{Manufacturer: "NVIDIA", Product: "DGX Spark"},
			CPU:    inventory.CPUFacts{Arch: "arm64", Model: "Grace"},
			Memory: inventory.MemoryFacts{TotalBytes: 128 << 30},
			NICs: []inventory.NICFacts{
				{Name: "eth0", MAC: "4c:bb:47:aa:bb:cc"},
			},
		},
		Labels: map[string]string{"rack": "b12"},
	}
}

// bigIntelHost is shaped like the docs/02 §2 second example: an Intel box
// with >= 1 TiB RAM. Since inventory.CPUFacts has no explicit vendor field
// (see doc.go), vendor comes from a label, as it would for an
// auto-derived label in the real system (docs/02 §2: "vendor" is one of
// the facts-derived labels).
func bigIntelHost() HostInput {
	return HostInput{
		Facts: inventory.Facts{
			System: inventory.SystemFacts{Manufacturer: "Dell", Product: "R760"},
			CPU:    inventory.CPUFacts{Arch: "x86_64", Model: "Intel(R) Xeon(R) Platinum 8480+"},
			Memory: inventory.MemoryFacts{TotalBytes: 2 << 40}, // 2 TiB
			NICs: []inventory.NICFacts{
				{Name: "eth0", MAC: "00:11:22:33:44:55"},
			},
		},
		Labels: map[string]string{"vendor": "intel"},
	}
}

func plainHost() HostInput {
	return HostInput{
		Facts: inventory.Facts{
			System: inventory.SystemFacts{Manufacturer: "Supermicro", Product: "X11"},
			CPU:    inventory.CPUFacts{Arch: "x86_64", Model: "AMD EPYC 7302"},
			Memory: inventory.MemoryFacts{TotalBytes: 64 << 30},
			NICs: []inventory.NICFacts{
				{Name: "eth0", MAC: "aa:bb:cc:dd:ee:ff"},
			},
		},
		Labels: map[string]string{"vendor": "amd"},
	}
}

// noDisksHost has zero disks, used to trigger a selector runtime error
// (out-of-range index) on rules that assume facts.disks[0] exists.
func noDisksHost() HostInput {
	return HostInput{
		Facts: inventory.Facts{
			CPU: inventory.CPUFacts{Arch: "x86_64"},
		},
	}
}

// --- docs/02 §2 examples, expressed in real CEL syntax -------------------

const dgxSparkSelector = `facts.nics.exists(n, oui(n.mac) in ["4C:BB:47", "44:49:C0", "74:25:54"]) && facts.cpu.arch == "arm64"`

const bigIntelSelector = `labels["vendor"] == "intel" && facts.memory.total_bytes >= TiB(1)`

func TestDocsExamples_DGXSpark(t *testing.T) {
	rule := Rule{ID: "r1", Name: "dgx-spark-arm64", Priority: 10, Selector: dgxSparkSelector, ProfileRef: "arm64-image"}
	eng, err := NewEngine([]Rule{rule})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	dec := eng.Evaluate(dgxSparkHost())
	if dec.Kind != Matched || dec.ProfileRef != "arm64-image" {
		t.Fatalf("dgx-spark host: got %+v, want Matched/arm64-image", dec)
	}

	dec = eng.Evaluate(bigIntelHost())
	if dec.Kind != NoMatch {
		t.Fatalf("intel host against dgx-spark rule: got %+v, want NoMatch", dec)
	}

	dec = eng.Evaluate(plainHost())
	if dec.Kind != NoMatch {
		t.Fatalf("plain host against dgx-spark rule: got %+v, want NoMatch", dec)
	}
}

func TestDocsExamples_BigIntel(t *testing.T) {
	rule := Rule{ID: "r2", Name: "intel-burnin", Priority: 10, Selector: bigIntelSelector, ProfileRef: "burnin-b"}
	eng, err := NewEngine([]Rule{rule})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	dec := eng.Evaluate(bigIntelHost())
	if dec.Kind != Matched || dec.ProfileRef != "burnin-b" {
		t.Fatalf("big intel host: got %+v, want Matched/burnin-b", dec)
	}

	small := bigIntelHost()
	small.Facts.Memory.TotalBytes = 512 << 30 // 512 GiB, under the 1 TiB bar
	dec = eng.Evaluate(small)
	if dec.Kind != NoMatch {
		t.Fatalf("sub-1TiB intel host: got %+v, want NoMatch", dec)
	}

	dec = eng.Evaluate(dgxSparkHost())
	if dec.Kind != NoMatch {
		t.Fatalf("dgx-spark host against intel rule: got %+v, want NoMatch", dec)
	}
}

// --- priority / tie-break semantics ---------------------------------------

func TestEvaluate_PriorityWinner(t *testing.T) {
	low := Rule{ID: "low", Name: "low", Priority: 1, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "generic"}
	high := Rule{ID: "high", Name: "high", Priority: 100, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "specific"}

	eng, err := NewEngine([]Rule{low, high})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	dec := eng.Evaluate(plainHost())
	if dec.Kind != Matched || dec.ProfileRef != "specific" {
		t.Fatalf("got %+v, want Matched/specific (highest priority wins)", dec)
	}
	if dec.Rule == nil || dec.Rule.ID != "high" {
		t.Fatalf("got winning rule %+v, want id=high", dec.Rule)
	}
}

func TestEvaluate_SamePrioritySameProfile_Matches(t *testing.T) {
	a := Rule{ID: "a", Name: "a", Priority: 5, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "generic"}
	b := Rule{ID: "b", Name: "b", Priority: 5, Selector: `"vendor" in labels`, ProfileRef: "generic"}

	eng, err := NewEngine([]Rule{a, b})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	dec := eng.Evaluate(plainHost())
	if dec.Kind != Matched || dec.ProfileRef != "generic" {
		t.Fatalf("got %+v, want Matched/generic (agreeing tie is fine)", dec)
	}
}

func TestEvaluate_SamePriorityDifferentProfile_Ambiguous(t *testing.T) {
	a := Rule{ID: "a", Name: "team-ml", Priority: 5, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "ml-worker"}
	b := Rule{ID: "b", Name: "team-storage", Priority: 5, Selector: `"vendor" in labels`, ProfileRef: "storage-node"}

	eng, err := NewEngine([]Rule{a, b})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	dec := eng.Evaluate(plainHost())
	if dec.Kind != Ambiguous {
		t.Fatalf("got %+v, want Ambiguous", dec)
	}
	if len(dec.Candidates) != 2 {
		t.Fatalf("got %d candidates, want 2: %+v", len(dec.Candidates), dec.Candidates)
	}
	gotIDs := map[string]bool{}
	for _, c := range dec.Candidates {
		gotIDs[c.ID] = true
	}
	if !gotIDs["a"] || !gotIDs["b"] {
		t.Fatalf("candidates missing expected rule ids: %+v", dec.Candidates)
	}
}

// A lower-priority rule matching too shouldn't affect an ambiguous verdict
// at the top priority, and shouldn't be reported as a candidate.
func TestEvaluate_AmbiguousIgnoresLowerPriorityMatches(t *testing.T) {
	a := Rule{ID: "a", Name: "a", Priority: 10, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "p1"}
	b := Rule{ID: "b", Name: "b", Priority: 10, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "p2"}
	c := Rule{ID: "c", Name: "c", Priority: 1, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "p3"}

	eng, err := NewEngine([]Rule{a, b, c})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	dec := eng.Evaluate(plainHost())
	if dec.Kind != Ambiguous {
		t.Fatalf("got %+v, want Ambiguous", dec)
	}
	if len(dec.Candidates) != 2 {
		t.Fatalf("got %d candidates, want 2 (lower-priority rule c should be excluded): %+v", len(dec.Candidates), dec.Candidates)
	}
}

// --- pins ------------------------------------------------------------------

func TestEvaluate_PinnedShortCircuits(t *testing.T) {
	// A rule that would always error if evaluated (out-of-range disk
	// index) — proves pinned hosts never even reach rule evaluation.
	always := Rule{ID: "boom", Name: "boom", Priority: 999, Selector: `facts.disks[0].name == "nvme0"`, ProfileRef: "whatever"}
	eng, err := NewEngine([]Rule{always})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	host := plainHost()
	host.Pinned = true
	dec := eng.Evaluate(host)
	if dec.Kind != Pinned {
		t.Fatalf("got %+v, want Pinned", dec)
	}
	if len(dec.Warnings) != 0 {
		t.Fatalf("pinned decision has warnings %v, want none (rule evaluation should be skipped entirely)", dec.Warnings)
	}
}

// --- runtime errors ----------------------------------------------------

func TestEvaluate_RuleRuntimeError_SkippedWithWarning(t *testing.T) {
	broken := Rule{ID: "broken", Name: "broken-rule", Priority: 50, Selector: `facts.disks[0].name == "nvme0"`, ProfileRef: "irrelevant"}
	fine := Rule{ID: "fine", Name: "fine-rule", Priority: 1, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "generic"}

	eng, err := NewEngine([]Rule{broken, fine})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	// noDisksHost has arch x86_64, so "fine" should match despite "broken" erroring.
	dec := eng.Evaluate(noDisksHost())
	if dec.Kind != Matched || dec.ProfileRef != "generic" {
		t.Fatalf("got %+v, want Matched/generic (broken rule should be skipped, not abort evaluation)", dec)
	}
	if len(dec.Warnings) != 1 {
		t.Fatalf("got %d warnings, want 1: %v", len(dec.Warnings), dec.Warnings)
	}
	if !strings.Contains(dec.Warnings[0], "broken-rule") {
		t.Fatalf("warning %q does not mention the erroring rule's name", dec.Warnings[0])
	}
}

func TestOUI_MalformedMAC_IsRuntimeError(t *testing.T) {
	rule := Rule{ID: "r", Name: "oui-rule", Priority: 1, Selector: `facts.nics.exists(n, oui(n.mac) == "4C:BB:47")`, ProfileRef: "p"}
	eng, err := NewEngine([]Rule{rule})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	host := HostInput{Facts: inventory.Facts{NICs: []inventory.NICFacts{{Name: "eth0", MAC: "not-a-mac"}}}}
	dec := eng.Evaluate(host)
	if dec.Kind != NoMatch {
		t.Fatalf("got %+v, want NoMatch", dec)
	}
	if len(dec.Warnings) != 1 {
		t.Fatalf("got %d warnings, want 1: %v", len(dec.Warnings), dec.Warnings)
	}
}

// --- compile errors ----------------------------------------------------

func TestCompile_SyntaxError(t *testing.T) {
	rule := Rule{ID: "bad", Name: "syntax-error-rule", Selector: `facts.cpu.arch ==`}
	_, err := Compile(rule)
	if err == nil {
		t.Fatal("expected an error for invalid CEL syntax")
	}
	if !strings.Contains(err.Error(), "syntax-error-rule") {
		t.Fatalf("error %q does not mention rule name", err)
	}
	if !strings.Contains(err.Error(), "bad") {
		t.Fatalf("error %q does not mention rule id", err)
	}
}

func TestCompile_NonBoolOutput(t *testing.T) {
	rule := Rule{ID: "bad2", Name: "non-bool-rule", Selector: `facts.cpu.arch`}
	_, err := Compile(rule)
	if err == nil {
		t.Fatal("expected an error for a non-bool selector")
	}
	if !strings.Contains(err.Error(), "non-bool-rule") {
		t.Fatalf("error %q does not mention rule name", err)
	}
	if !strings.Contains(err.Error(), "bool") {
		t.Fatalf("error %q does not explain the bool requirement", err)
	}
}

func TestCompile_UnknownIdentifier(t *testing.T) {
	rule := Rule{ID: "bad3", Name: "unknown-var-rule", Selector: `facts.cpu.arch == weirdvar`}
	_, err := Compile(rule)
	if err == nil {
		t.Fatal("expected an error for an undeclared identifier")
	}
	if !strings.Contains(err.Error(), "unknown-var-rule") {
		t.Fatalf("error %q does not mention rule name", err)
	}
}

func TestNewEngine_PartialCompileFailure(t *testing.T) {
	good := Rule{ID: "good", Name: "good", Priority: 1, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "p"}
	bad := Rule{ID: "bad", Name: "bad", Priority: 1, Selector: `not valid cel (`}

	eng, err := NewEngine([]Rule{good, bad})
	if err == nil {
		t.Fatal("expected a non-nil error for the bad rule")
	}
	if !strings.Contains(err.Error(), "bad") {
		t.Fatalf("aggregate error %q does not mention the failing rule", err)
	}
	// The engine should still be usable with the rule(s) that did compile.
	if eng == nil {
		t.Fatal("NewEngine returned nil engine alongside partial failure")
	}
	if len(eng.Rules()) != 1 {
		t.Fatalf("got %d compiled rules, want 1 (only the good one)", len(eng.Rules()))
	}
	dec := eng.Evaluate(plainHost())
	if dec.Kind != Matched {
		t.Fatalf("got %+v, want Matched using the surviving good rule", dec)
	}
}

// --- fleet diff ----------------------------------------------------------

func TestDiff_Buckets(t *testing.T) {
	decisions := map[string]Decision{
		"assign-me":  {Kind: Matched, ProfileRef: "gpu-worker"},
		"change-me":  {Kind: Matched, ProfileRef: "gpu-worker-v2"},
		"clear-me":   {Kind: NoMatch},
		"stay-put":   {Kind: Matched, ProfileRef: "storage"},
		"ambiguous1": {Kind: Ambiguous, Candidates: []Rule{{ID: "x"}, {ID: "y"}}},
		"pinned1":    {Kind: Pinned},
		"never-seen": {Kind: NoMatch},
	}
	current := map[string]string{
		"change-me": "gpu-worker-v1",
		"clear-me":  "old-profile",
		"stay-put":  "storage",
		"pinned1":   "manually-pinned-profile",
		// assign-me, ambiguous1, never-seen: unassigned.
	}

	d := Diff(current, decisions)

	assertHostIDs(t, "WouldAssign", d.WouldAssign, "assign-me")
	assertHostIDs(t, "WouldChange", d.WouldChange, "change-me")
	assertHostIDs(t, "WouldClear", d.WouldClear, "clear-me")
	assertHostIDs(t, "Ambiguous", d.Ambiguous, "ambiguous1")
	assertHostIDs(t, "Unchanged", d.Unchanged, "never-seen", "pinned1", "stay-put")

	counts := d.Counts()
	if counts["would-assign"] != 1 || counts["would-change"] != 1 || counts["would-clear"] != 1 ||
		counts["ambiguous"] != 1 || counts["unchanged"] != 3 {
		t.Fatalf("unexpected counts: %+v", counts)
	}
}

func assertHostIDs(t *testing.T, bucket string, got []HostDiff, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d hosts %v, want %d %v", bucket, len(got), hostIDs(got), len(want), want)
	}
	gotSet := map[string]bool{}
	for _, hd := range got {
		gotSet[hd.HostID] = true
	}
	for _, w := range want {
		if !gotSet[w] {
			t.Fatalf("%s: missing expected host %q, got %v", bucket, w, hostIDs(got))
		}
	}
}

func hostIDs(hds []HostDiff) []string {
	out := make([]string, len(hds))
	for i, hd := range hds {
		out[i] = hd.HostID
	}
	return out
}

func TestDiff_DeterministicOrder(t *testing.T) {
	decisions := map[string]Decision{}
	for i := 0; i < 20; i++ {
		decisions[fmt.Sprintf("host-%02d", i)] = Decision{Kind: Matched, ProfileRef: "p"}
	}
	d1 := Diff(nil, decisions)
	d2 := Diff(nil, decisions)
	if len(d1.WouldAssign) != 20 || len(d2.WouldAssign) != 20 {
		t.Fatalf("unexpected bucket sizes")
	}
	for i := range d1.WouldAssign {
		if d1.WouldAssign[i].HostID != d2.WouldAssign[i].HostID {
			t.Fatalf("non-deterministic order at index %d: %q vs %q", i, d1.WouldAssign[i].HostID, d2.WouldAssign[i].HostID)
		}
	}
}

// --- EvaluateFleet ---------------------------------------------------------

func TestEvaluateFleet(t *testing.T) {
	rule := Rule{ID: "r", Name: "r", Priority: 1, Selector: `facts.cpu.arch == "x86_64"`, ProfileRef: "generic"}
	eng, err := NewEngine([]Rule{rule})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	fleet := map[string]HostInput{
		"h1": plainHost(),
		"h2": dgxSparkHost(),
	}
	decisions := eng.EvaluateFleet(fleet)
	if len(decisions) != 2 {
		t.Fatalf("got %d decisions, want 2", len(decisions))
	}
	if decisions["h1"].Kind != Matched {
		t.Fatalf("h1: got %+v, want Matched", decisions["h1"])
	}
	if decisions["h2"].Kind != NoMatch {
		t.Fatalf("h2 (arm64): got %+v, want NoMatch", decisions["h2"])
	}
}
