package rules

import (
	"fmt"
	"testing"
)

// benchFleet builds n hosts cycling through a handful of shapes so rules mix
// matches, non-matches, and (occasionally) runtime errors — a closer
// approximation of a real fleet than n copies of one host.
func benchFleet(n int) map[string]HostInput {
	shapes := []func() HostInput{dgxSparkHost, bigIntelHost, plainHost, noDisksHost}
	fleet := make(map[string]HostInput, n)
	for i := 0; i < n; i++ {
		fleet[fmt.Sprintf("host-%05d", i)] = shapes[i%len(shapes)]()
	}
	return fleet
}

// benchRules builds n selectors touching facts, labels, exists(), oui(),
// and the byte-unit helpers, at varying priorities, so the benchmark
// exercises the same code paths the correctness tests do.
func benchRules(n int) []Rule {
	rules := make([]Rule, n)
	for i := 0; i < n; i++ {
		var selector string
		switch i % 4 {
		case 0:
			selector = `facts.nics.exists(n, oui(n.mac) in ["4C:BB:47", "44:49:C0", "74:25:54"]) && facts.cpu.arch == "arm64"`
		case 1:
			selector = `labels["vendor"] == "intel" && facts.memory.total_bytes >= TiB(1)`
		case 2:
			selector = `facts.cpu.arch == "x86_64" && facts.memory.total_bytes >= GiB(32)`
		case 3:
			selector = `"rack" in labels || facts.cpu.sockets >= 1`
		}
		rules[i] = Rule{
			ID:         fmt.Sprintf("bench-%d", i),
			Name:       fmt.Sprintf("bench-rule-%d", i),
			Priority:   i % 5,
			Selector:   selector,
			ProfileRef: fmt.Sprintf("profile-%d", i%3),
		}
	}
	return rules
}

// BenchmarkEvaluate_1000Hosts_20Rules is the target benchmark from the
// build spec: Evaluate (single host) against a 20-rule engine, reported
// per-op so it's directly comparable to "evaluate one host" cost; run with
// -benchtime=1000x (or just read ns/op * 1000 * fleet size) to reason about
// full-fleet cost.
func BenchmarkEvaluate_1000Hosts_20Rules(b *testing.B) {
	eng, err := NewEngine(benchRules(20))
	if err != nil {
		b.Fatalf("NewEngine: %v", err)
	}
	fleet := benchFleet(1000)
	hosts := make([]HostInput, 0, len(fleet))
	for _, h := range fleet {
		hosts = append(hosts, h)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		eng.Evaluate(hosts[i%len(hosts)])
	}
}

// BenchmarkEvaluateFleet_1000Hosts_20Rules times one full
// EvaluateFleet(1000 hosts) call per iteration against a 20-rule engine —
// the actual dry-run/reconcile-tick shape.
func BenchmarkEvaluateFleet_1000Hosts_20Rules(b *testing.B) {
	eng, err := NewEngine(benchRules(20))
	if err != nil {
		b.Fatalf("NewEngine: %v", err)
	}
	fleet := benchFleet(1000)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = eng.EvaluateFleet(fleet)
	}
}

func TestMacOUI(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "4c:bb:47:aa:bb:cc", want: "4C:BB:47"},
		{in: "4C:BB:47:AA:BB:CC", want: "4C:BB:47"},
		{in: "4c-bb-47-aa-bb-cc", want: "4C:BB:47"},
		{in: "not-a-mac-address", wantErr: true},
		{in: "", wantErr: true},
		{in: "4c:bb", wantErr: true},
	}
	for _, c := range cases {
		got, err := macOUI(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("macOUI(%q): expected error, got %q", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("macOUI(%q): unexpected error: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("macOUI(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
