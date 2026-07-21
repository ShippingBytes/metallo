package ui

import (
	"strings"
	"testing"
)

// TestReferenceDocsRender checks the four embedded docs/reference/*.md files
// render without error via goldmark and carry their expected top-level
// heading. The render itself happens once at package init (renderRef); if an
// embed or goldmark failure occurred the cache vars would be empty and
// these assertions would fail — so this also guards the embed wiring.
func TestReferenceDocsRender(t *testing.T) {
	tests := []struct {
		name string
		got  string // HTML body
		want string // a substring expected in the rendered HTML
	}{
		{"cel-selectors", string(celHelp()), "<h1>CEL placement selectors</h1>"},
		{"seed-templates", string(seedHelp()), "<h1>Profile seed templates</h1>"},
		{"lifecycle-states", string(lifecycleHelp()), "<h1>Host lifecycle, actions, and the reconciler</h1>"},
		{"fleet-flow", string(flowHelp()), "<h1>Fleet flow — discovery to provision</h1>"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got == "" {
				t.Fatalf("%s: rendered HTML is empty (embed or goldmark failure)", tc.name)
			}
			if !strings.Contains(tc.got, tc.want) {
				t.Errorf("%s: rendered HTML missing %q\ngot (first 400 chars): %s", tc.name, tc.want, truncate(tc.got, 400))
			}
		})
	}
}

// TestReferenceDocsContainKeyContent sanity-checks that a few load-bearing
// strings from the source-of-truth code survive the markdown render — so a
// future edit that drifts the docs away from the code is more likely to be
// caught here.
func TestReferenceDocsContainKeyContent(t *testing.T) {
	cel := string(celHelp())
	// goldmark HTML-escapes " to &quot; inside code spans/blocks, so the
	// rendered HTML carries labels[&quot;vendor&quot;] rather than
	// labels["vendor"].
	if !strings.Contains(cel, "labels[&quot;vendor&quot;]") {
		t.Errorf("cel-selectors: missing the vendor-as-label guidance")
	}
	if !strings.Contains(cel, "TiB(1)") {
		t.Errorf("cel-selectors: missing the TiB() helper example")
	}
	if !strings.Contains(cel, "facts.nics.exists") {
		t.Errorf("cel-selectors: missing the nics.exists() example")
	}

	seed := string(seedHelp())
	if !strings.Contains(seed, "missingkey=error") {
		t.Errorf("seed-templates: missing the missingkey=error behavior note")
	}
	if !strings.Contains(seed, ".Host.Serial") {
		t.Errorf("seed-templates: missing the .Host.Serial field example")
	}

	lifecycle := string(lifecycleHelp())
	if !strings.Contains(lifecycle, "ambiguous") {
		t.Errorf("lifecycle-states: missing the ambiguous state")
	}
	if !strings.Contains(lifecycle, "NO automatic retries") {
		t.Errorf("lifecycle-states: missing the provision-no-retry invariant")
	}

	flow := string(flowHelp())
	if !strings.Contains(flow, "discovered") || !strings.Contains(flow, "provisioned") {
		t.Errorf("fleet-flow: missing the discovered/provisioned state mentions")
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
