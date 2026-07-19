package rules

import (
	"errors"
	"fmt"
	"sort"

	"github.com/google/cel-go/cel"
)

// CompiledRule is a Rule whose Selector has been parsed, type-checked, and
// turned into an evaluable CEL program against the shared environment
// (newCELEnv). Build one via Compile or Engine construction; the zero value
// is not usable.
type CompiledRule struct {
	Rule Rule

	program cel.Program
}

// Compile parses, checks, and plans rule.Selector against the package's CEL
// environment. On failure the returned error names the rule (Name and ID)
// and includes cel-go's own issue detail (expression position, expected vs.
// actual type, etc.) so a bad rule is easy to locate in a UI or log line.
func Compile(rule Rule) (CompiledRule, error) {
	env, err := newCELEnv()
	if err != nil {
		// newCELEnv only fails if this package's own function/variable
		// declarations conflict with each other, which is a programming
		// error, not a rule-authoring one — still surfaced rather than
		// panicking.
		return CompiledRule{}, fmt.Errorf("rules: building CEL environment: %w", err)
	}
	return compileWithEnv(env, rule)
}

func compileWithEnv(env *cel.Env, rule Rule) (CompiledRule, error) {
	ast, issues := env.Compile(rule.Selector)
	if issues != nil && issues.Err() != nil {
		return CompiledRule{}, fmt.Errorf("rules: compiling rule %q (%s): %w", rule.Name, rule.ID, issues.Err())
	}
	if !ast.OutputType().IsExactType(cel.BoolType) {
		return CompiledRule{}, fmt.Errorf("rules: compiling rule %q (%s): selector must evaluate to bool, got %s",
			rule.Name, rule.ID, ast.OutputType())
	}
	prg, err := env.Program(ast)
	if err != nil {
		return CompiledRule{}, fmt.Errorf("rules: planning rule %q (%s): %w", rule.Name, rule.ID, err)
	}
	return CompiledRule{Rule: rule, program: prg}, nil
}

// Engine holds a fixed, pre-compiled set of PlacementRules and evaluates
// HostInputs against them (docs/02-architecture.md §2).
type Engine struct {
	rules []CompiledRule
}

// NewEngine compiles every rule and returns an Engine over the successfully
// compiled ones. If any rule fails to compile, NewEngine returns a non-nil
// error joining every failure (errors.Join) — the caller decides whether a
// partially-usable Engine (the rules that did compile) is acceptable; the
// returned Engine is always usable (it just excludes the rules that
// errored) so a UI can save/report the rest.
func NewEngine(rs []Rule) (*Engine, error) {
	env, err := newCELEnv()
	if err != nil {
		return nil, fmt.Errorf("rules: building CEL environment: %w", err)
	}

	compiled := make([]CompiledRule, 0, len(rs))
	var errs []error
	for _, r := range rs {
		cr, err := compileWithEnv(env, r)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		compiled = append(compiled, cr)
	}

	e := NewEngineFromCompiled(compiled)
	if len(errs) > 0 {
		return e, errors.Join(errs...)
	}
	return e, nil
}

// NewEngineFromCompiled builds an Engine directly from already-compiled
// rules (e.g. compiled once by Compile and cached, or the survivors of a
// NewEngine call that had partial failures).
func NewEngineFromCompiled(rs []CompiledRule) *Engine {
	e := &Engine{rules: make([]CompiledRule, len(rs))}
	copy(e.rules, rs)
	return e
}

// Rules returns the engine's compiled rules, in the order they were given.
func (e *Engine) Rules() []CompiledRule {
	out := make([]CompiledRule, len(e.rules))
	copy(out, e.rules)
	return out
}

// Evaluate scores host against every compiled rule and returns the single
// Decision (docs/02-architecture.md §2):
//
//   - host.Pinned short-circuits everything: Decision{Kind: Pinned} with no
//     rules evaluated at all, since an explicit per-host DesiredState always
//     beats rules.
//   - Otherwise every rule's selector is evaluated. A rule whose selector
//     errors at runtime (e.g. references a field this host doesn't have) is
//     skipped for this host and recorded in Decision.Warnings; evaluation
//     continues with the remaining rules.
//   - Among the rules whose selector evaluated true, the highest Priority
//     wins. If every rule at that priority agrees on ProfileRef, Kind is
//     Matched. If they disagree, Kind is Ambiguous and Candidates holds the
//     tied rules.
//   - If no rule matched, Kind is NoMatch.
func (e *Engine) Evaluate(host HostInput) Decision {
	if host.Pinned {
		return Decision{Kind: Pinned}
	}

	vars := map[string]any{
		"facts":  factsToCEL(host.Facts),
		"labels": labelsToCEL(host.Labels),
	}

	var warnings []string
	var matched []Rule
	for _, cr := range e.rules {
		out, _, err := cr.program.Eval(vars)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("rule %q (%s): %v", cr.Rule.Name, cr.Rule.ID, err))
			continue
		}
		b, ok := out.Value().(bool)
		if !ok {
			// newCELEnv/compileWithEnv already reject non-bool output
			// types at compile time, so this only fires for a dynamic
			// result CEL itself couldn't statically type (rare, since
			// `facts` is dyn) — treat it the same as a runtime error
			// rather than panicking.
			warnings = append(warnings, fmt.Sprintf("rule %q (%s): selector did not evaluate to bool (got %T)", cr.Rule.Name, cr.Rule.ID, out.Value()))
			continue
		}
		if b {
			matched = append(matched, cr.Rule)
		}
	}

	if len(matched) == 0 {
		return Decision{Kind: NoMatch, Warnings: warnings}
	}

	top := matched[0].Priority
	for _, r := range matched[1:] {
		if r.Priority > top {
			top = r.Priority
		}
	}
	var winners []Rule
	for _, r := range matched {
		if r.Priority == top {
			winners = append(winners, r)
		}
	}

	profile := winners[0].ProfileRef
	agree := true
	for _, r := range winners[1:] {
		if r.ProfileRef != profile {
			agree = false
			break
		}
	}

	if agree {
		w := winners[0]
		return Decision{Kind: Matched, Rule: &w, ProfileRef: profile, Warnings: warnings}
	}
	return Decision{Kind: Ambiguous, Candidates: winners, Warnings: warnings}
}

// EvaluateFleet runs Evaluate for every host, keyed by an opaque host
// identifier (typically the host UUID/ID string owned by internal/store).
func (e *Engine) EvaluateFleet(hosts map[string]HostInput) map[string]Decision {
	out := make(map[string]Decision, len(hosts))
	for id, h := range hosts {
		out[id] = e.Evaluate(h)
	}
	return out
}

// DiffAction is the dry-run bucket a host's rule-driven outcome falls into
// relative to its current profile assignment (docs/02 §2: "this would
// reprovision 214 hosts" before any rule change is allowed to act).
type DiffAction int

const (
	// Unchanged means the rule-driven outcome doesn't move the host from its
	// current profile. Also used for Pinned hosts — a pin means rule
	// evaluation is not the thing driving this host's DesiredState at all,
	// so there is nothing for a rule-change dry-run to report for it.
	Unchanged DiffAction = iota
	// WouldAssign means the host currently has no profile, and a rule would now
	// give it one.
	WouldAssign
	// WouldChange means the host currently has a profile, and a rule would now
	// assign a *different* one.
	WouldChange
	// WouldClear means the host currently has a profile, and no rule matches it
	// anymore.
	WouldClear
	// DiffAmbiguous means the host's Decision is Ambiguous — parked, alarmed,
	// nothing provisioned, regardless of its current profile.
	DiffAmbiguous
)

// String implements fmt.Stringer for DiffAction.
func (a DiffAction) String() string {
	switch a {
	case Unchanged:
		return "unchanged"
	case WouldAssign:
		return "would-assign"
	case WouldChange:
		return "would-change"
	case WouldClear:
		return "would-clear"
	case DiffAmbiguous:
		return "ambiguous"
	default:
		return fmt.Sprintf("DiffAction(%d)", int(a))
	}
}

// HostDiff is one host's row in a FleetDiff.
type HostDiff struct {
	HostID   string
	Current  string // current profile ref, or "" if unassigned
	Decision Decision
	Action   DiffAction
}

// FleetDiff is the dry-run result of comparing a fleet's current profile
// assignments against a fresh rule evaluation — the data a "this would
// reprovision N hosts, confirm?" UI is built from.
type FleetDiff struct {
	WouldAssign []HostDiff
	WouldChange []HostDiff
	WouldClear  []HostDiff
	Ambiguous   []HostDiff
	Unchanged   []HostDiff
}

// Counts summarizes the diff for a one-line confirmation prompt.
func (d FleetDiff) Counts() map[string]int {
	return map[string]int{
		WouldAssign.String():   len(d.WouldAssign),
		WouldChange.String():   len(d.WouldChange),
		WouldClear.String():    len(d.WouldClear),
		DiffAmbiguous.String(): len(d.Ambiguous),
		Unchanged.String():     len(d.Unchanged),
	}
}

// Diff compares each host's current profile assignment (current[hostID],
// "" meaning unassigned) against its freshly evaluated Decision, bucketing
// every host into exactly one of Unchanged / WouldAssign / WouldChange /
// WouldClear / Ambiguous. Hosts are visited in sorted hostID order so the
// result — and any report built from it — is deterministic.
func Diff(current map[string]string, decisions map[string]Decision) FleetDiff {
	ids := make([]string, 0, len(decisions))
	for id := range decisions {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var d FleetDiff
	for _, id := range ids {
		dec := decisions[id]
		cur := current[id]
		hd := HostDiff{HostID: id, Current: cur, Decision: dec}

		switch dec.Kind {
		case Pinned:
			hd.Action = Unchanged
			d.Unchanged = append(d.Unchanged, hd)
		case Ambiguous:
			hd.Action = DiffAmbiguous
			d.Ambiguous = append(d.Ambiguous, hd)
		case NoMatch:
			if cur == "" {
				hd.Action = Unchanged
				d.Unchanged = append(d.Unchanged, hd)
			} else {
				hd.Action = WouldClear
				d.WouldClear = append(d.WouldClear, hd)
			}
		case Matched:
			switch cur {
			case "":
				hd.Action = WouldAssign
				d.WouldAssign = append(d.WouldAssign, hd)
			case dec.ProfileRef:
				hd.Action = Unchanged
				d.Unchanged = append(d.Unchanged, hd)
			default:
				hd.Action = WouldChange
				d.WouldChange = append(d.WouldChange, hd)
			}
		}
	}
	return d
}
