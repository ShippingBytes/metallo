package rules

import (
	"fmt"

	"github.com/shippingbytes/metallo/internal/inventory"
)

// Rule is the source form of a PlacementRule (docs/02-architecture.md §2):
// a CEL selector over facts+labels bound to a HostProfile reference, with an
// integer priority. It is the wire/storage shape — Compile turns it into a
// CompiledRule ready for evaluation.
type Rule struct {
	// ID is a stable identifier (e.g. a UUID or slug) used to reference the
	// rule in warnings, diffs, and ambiguity reports. Not interpreted by
	// this package.
	ID string
	// Name is a human-readable label, used in error/warning messages.
	Name string
	// Priority: higher wins. Ties among rules that agree on ProfileRef are
	// harmless; ties that disagree produce Ambiguous (docs/02 §2).
	Priority int
	// Selector is a CEL expression evaluated against `facts` and `labels`
	// (see doc.go and env.go for the exact vocabulary). Must evaluate to a
	// bool.
	Selector string
	// ProfileRef identifies the HostProfile (or recurring action) this rule
	// binds to when it matches. Opaque to this package.
	ProfileRef string
}

// HostInput is a host's evaluation-time state: its typed facts, its
// freeform+auto-derived labels, and whether it carries a pin.
//
// Design choice: HostInput.Facts is internal/inventory.Facts directly, not a
// neutral copy. Rationale: inventory.Facts already *is* the neutral,
// JSON-tagged shape defined by the binding inspection contract
// (docs/notes/inspection-contract.md) — duplicating it here would just be a
// second copy to keep in sync with that contract for no benefit, and
// internal/inventory does not import internal/rules, so there is no import
// cycle. Anything that isn't naturally "facts" (labels, pin state) stays
// neutral to this package since inventory doesn't own those concepts.
type HostInput struct {
	Facts  inventory.Facts
	Labels map[string]string
	Pinned bool
}

// DecisionKind identifies which of the four evaluation outcomes a Decision
// represents (docs/02-architecture.md §2: highest-priority wins, a tie
// between differing profiles is ambiguous, a pin beats rules).
type DecisionKind int

const (
	// NoMatch is returned when no rule's selector matched this host.
	NoMatch DecisionKind = iota
	// Matched is returned when a single profile won, either because it was the unique
	// highest-priority match, or every rule tied at the highest priority
	// agrees on the same ProfileRef.
	Matched
	// Ambiguous is returned when two or more rules tied at the highest matching priority
	// but disagree on ProfileRef. The host is parked, nothing is
	// provisioned, until the tie is broken (docs/02 §2).
	Ambiguous
	// Pinned is returned when host.Pinned was set, so rule evaluation was short-circuited
	// entirely — an explicit per-host DesiredState always beats rules.
	Pinned
)

// String implements fmt.Stringer for DecisionKind.
func (k DecisionKind) String() string {
	switch k {
	case NoMatch:
		return "NoMatch"
	case Matched:
		return "Matched"
	case Ambiguous:
		return "Ambiguous"
	case Pinned:
		return "Pinned"
	default:
		return fmt.Sprintf("DecisionKind(%d)", int(k))
	}
}

// Decision is the outcome of evaluating one HostInput against an Engine's
// rule set. Exactly one of the Kind-specific fields is meaningful for a
// given Kind:
//
//   - Matched:    Rule and ProfileRef are set.
//   - Ambiguous:  Candidates holds the tied, differing-profile rules
//     (all at the winning priority).
//   - NoMatch:    no extra fields set.
//   - Pinned:     no extra fields set; Warnings is always empty for Pinned
//     since rule evaluation is skipped entirely.
//
// Warnings collects one entry per rule that errored at evaluation time
// (e.g. a selector referencing a field absent on this host) — that rule is
// skipped for this host, evaluation continues, and the error is surfaced
// here rather than aborting the whole Decision.
type Decision struct {
	Kind DecisionKind

	// Rule is the winning rule when Kind == Matched. When multiple
	// same-priority rules agreed on the same ProfileRef, this is the first
	// of them in the input order — informational only, since they all
	// share ProfileRef.
	Rule *Rule
	// ProfileRef is the winning profile when Kind == Matched.
	ProfileRef string

	// Candidates holds the tied, differing-profile rules when
	// Kind == Ambiguous.
	Candidates []Rule

	Warnings []string
}
