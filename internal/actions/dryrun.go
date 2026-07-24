package actions

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/rules"
	"github.com/shippingbytes/metallo/internal/store"
)

// DryRunStore is the read-only slice of the store a rules dry-run needs.
// Both *store.Store and the api layer's store interface satisfy it.
type DryRunStore interface {
	ListHosts(ctx context.Context) ([]store.Host, error)
	ListRules(ctx context.Context) ([]store.Rule, error)
	GetLatestSnapshot(ctx context.Context, hostID uuid.UUID) (store.Snapshot, error)
}

// DryRunHost is one host's row in a dry-run bucket.
type DryRunHost struct {
	HostID         string `json:"host_id"`
	CurrentProfile string `json:"current_profile_id,omitempty"`
	NewProfile     string `json:"new_profile_id,omitempty"`
	Rule           string `json:"rule,omitempty"`
}

// DryRunResult is the response shape of POST /api/v1/rules/dry-run: the
// fleet-wide "this would reprovision N hosts" surface docs/02-architecture.md
// §2 requires before any rule change is allowed to act. "Current" is each
// host's desired_profile_id — the slot rules stamp.
type DryRunResult struct {
	Counts      map[string]int `json:"counts"`
	WouldAssign []DryRunHost   `json:"would_assign"`
	WouldChange []DryRunHost   `json:"would_change"`
	WouldClear  []DryRunHost   `json:"would_clear"`
	Ambiguous   []DryRunHost   `json:"ambiguous"`
	Skipped     int            `json:"skipped_no_facts"`
}

// DryRun evaluates ruleSet (pass nil to use the stored rules) over every
// host that has facts and diffs the outcome against current desired-profile
// assignments via internal/rules.Diff. Nothing is written.
func DryRun(ctx context.Context, st DryRunStore, ruleSet []store.Rule) (DryRunResult, error) {
	if ruleSet == nil {
		stored, err := st.ListRules(ctx)
		if err != nil {
			return DryRunResult{}, fmt.Errorf("listing rules: %w", err)
		}
		ruleSet = stored
	}
	engine, err := rules.NewEngine(ToRuleSpecs(ruleSet))
	if err != nil {
		// Rules are compile-validated on write; refuse a dry-run over a
		// partially-broken set rather than reporting a misleading diff.
		return DryRunResult{}, fmt.Errorf("compiling rules: %w", err)
	}

	hosts, err := st.ListHosts(ctx)
	if err != nil {
		return DryRunResult{}, fmt.Errorf("listing hosts: %w", err)
	}

	inputs := map[string]rules.HostInput{}
	current := map[string]string{}
	skipped := 0
	for _, h := range hosts {
		snap, err := st.GetLatestSnapshot(ctx, h.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				skipped++ // never inspected: no facts to evaluate
				continue
			}
			return DryRunResult{}, fmt.Errorf("loading snapshot for host %s: %w", h.ID, err)
		}
		input, err := HostInputFromSnapshot(h, snap)
		if err != nil {
			return DryRunResult{}, err
		}
		inputs[h.ID.String()] = input
		if h.DesiredProfileID != nil {
			current[h.ID.String()] = h.DesiredProfileID.String()
		}
	}

	diff := rules.Diff(current, engine.EvaluateFleet(inputs))

	res := DryRunResult{
		Counts:      diff.Counts(),
		WouldAssign: dryRunHosts(diff.WouldAssign),
		WouldChange: dryRunHosts(diff.WouldChange),
		WouldClear:  dryRunHosts(diff.WouldClear),
		Ambiguous:   dryRunHosts(diff.Ambiguous),
		Skipped:     skipped,
	}
	return res, nil
}

func dryRunHosts(in []rules.HostDiff) []DryRunHost {
	out := make([]DryRunHost, 0, len(in))
	for _, d := range in {
		h := DryRunHost{HostID: d.HostID, CurrentProfile: d.Current, NewProfile: d.Decision.ProfileRef}
		if d.Decision.Rule != nil {
			h.Rule = d.Decision.Rule.Name
		}
		out = append(out, h)
	}
	return out
}
