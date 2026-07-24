package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/inventory"
	"github.com/shippingbytes/metallo/internal/rules"
	"github.com/shippingbytes/metallo/internal/store"
)

// ReconcilerPrincipal is the created_by value on reconciler-enqueued
// actions; the provision executor uses it to distinguish rule-driven work
// (state "inspected" only) from explicit operator actions (which may
// reprovision).
const ReconcilerPrincipal = "reconciler"

// ReconcilerConfig configures the periodic reconcile loop.
type ReconcilerConfig struct {
	Store  Store
	Logger *slog.Logger

	// Interval between reconcile passes (default 30s).
	Interval time.Duration
	// AutoInspect enables (a): discovered hosts are booted into the
	// inspection ramdisk automatically — the zero-touch half of the money
	// demo. Server flag, default on.
	AutoInspect bool
}

// Reconciler drives the Phase 3 control loop (docs/02-architecture.md §2):
// every tick it
//
//	(a) enqueues an inspect action for each discovered host (at most once,
//	    ever, per host — explicit retries only, so a flaky host can never
//	    become a silent boot loop);
//	(b) evaluates the PlacementRules over every inspected/ambiguous host's
//	    facts+labels, stamping the winning profile into desired_profile_id
//	    ONLY when that slot is empty (a rule-driven change of an existing
//	    assignment is never auto-applied — it surfaces as a pending diff in
//	    POST /api/v1/rules/dry-run instead) and parking rule ties as
//	    "ambiguous";
//	(c) enqueues a provision action for each host observed "inspected"
//	    whose desired profile differs from its provisioned one and that has
//	    no action in flight. Hosts already "provisioned" are never
//	    reprovisioned by rules — that requires an explicit operator action.
type Reconciler struct {
	cfg    ReconcilerConfig
	logger *slog.Logger
}

// NewReconciler builds a Reconciler, applying defaults.
func NewReconciler(cfg ReconcilerConfig) *Reconciler {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 30 * time.Second
	}
	return &Reconciler{cfg: cfg, logger: cfg.Logger}
}

// Run ticks until ctx is cancelled. The first pass runs after one interval,
// not immediately — a freshly started server finishes wiring (HTTP listener
// up, engine claiming) before the loop can enqueue work.
func (r *Reconciler) Run(ctx context.Context) {
	r.logger.Info("reconciler started",
		slog.Duration("interval", r.cfg.Interval),
		slog.Bool("auto_inspect", r.cfg.AutoInspect),
	)
	ticker := time.NewTicker(r.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			r.logger.Info("reconciler stopped")
			return
		case <-ticker.C:
			if err := r.ReconcileOnce(ctx); err != nil && ctx.Err() == nil {
				r.logger.Error("reconcile pass failed", slog.String("error", err.Error()))
			}
		}
	}
}

// ReconcileOnce runs a single reconcile pass.
func (r *Reconciler) ReconcileOnce(ctx context.Context) error {
	st := r.cfg.Store

	hosts, err := st.ListHosts(ctx)
	if err != nil {
		return fmt.Errorf("listing hosts: %w", err)
	}

	engine, err := r.compileRules(ctx)
	if err != nil {
		return err
	}

	for _, h := range hosts {
		switch h.State {
		case store.HostStateDiscovered:
			if r.cfg.AutoInspect {
				r.maybeAutoInspect(ctx, h)
			}
		case store.HostStateInspected, store.HostStateAmbiguous:
			r.evaluateHost(ctx, engine, h)
		}
	}
	return nil
}

// compileRules loads and compiles the current rule set. Selectors are
// validated at write time (internal/api), so compile failures here are
// rare; failing rules are logged and skipped (the rules.Engine returned by
// NewEngine still evaluates the survivors).
func (r *Reconciler) compileRules(ctx context.Context) (*rules.Engine, error) {
	stored, err := r.cfg.Store.ListRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing rules: %w", err)
	}
	engine, err := rules.NewEngine(ToRuleSpecs(stored))
	if err != nil {
		r.logger.Warn("some placement rules failed to compile and are skipped", slog.String("error", err.Error()))
	}
	return engine, nil
}

// maybeAutoInspect enqueues an inspect action for a discovered host, at
// most once ever (see CountActionsByHostAndType's rationale) and never
// while another action is in flight.
func (r *Reconciler) maybeAutoInspect(ctx context.Context, h store.Host) {
	st := r.cfg.Store
	everInspected, err := st.CountActionsByHostAndType(ctx, h.ID, store.ActionTypeInspect)
	if err != nil {
		r.logger.Error("auto-inspect check failed", slog.String("host_id", h.ID.String()), slog.String("error", err.Error()))
		return
	}
	if everInspected > 0 {
		return
	}
	active, err := st.CountActiveActionsByHost(ctx, h.ID)
	if err != nil || active > 0 {
		return
	}
	a, err := st.CreateAction(ctx, store.CreateActionParams{
		HostID:    h.ID,
		Type:      store.ActionTypeInspect,
		CreatedBy: ReconcilerPrincipal,
	})
	if err != nil {
		r.logger.Error("enqueueing auto-inspect failed", slog.String("host_id", h.ID.String()), slog.String("error", err.Error()))
		return
	}
	r.logger.Info("auto-inspect enqueued", slog.String("host_id", h.ID.String()), slog.String("action_id", a.ID.String()))
}

// evaluateHost runs the placement rules over one inspected/ambiguous host
// and applies the (b)/(c) halves of the loop.
func (r *Reconciler) evaluateHost(ctx context.Context, engine *rules.Engine, h store.Host) {
	st := r.cfg.Store
	log := r.logger.With(slog.String("host_id", h.ID.String()))

	input, ok := r.hostInput(ctx, h)
	if !ok {
		return // no facts yet — nothing to evaluate
	}
	dec := engine.Evaluate(input)
	for _, w := range dec.Warnings {
		log.Warn("rule evaluation warning", slog.String("warning", w))
	}

	switch dec.Kind {
	case rules.Ambiguous:
		names := make([]string, 0, len(dec.Candidates))
		for _, c := range dec.Candidates {
			names = append(names, fmt.Sprintf("%s->%s", c.Name, c.ProfileRef))
		}
		if h.State != store.HostStateAmbiguous {
			if _, err := st.SetHostState(ctx, h.ID, store.HostStateAmbiguous); err != nil {
				log.Error("parking host ambiguous failed", slog.String("error", err.Error()))
				return
			}
		}
		log.Warn("placement ambiguous: tied rules disagree on profile — host parked, nothing provisioned",
			slog.String("candidates", strings.Join(names, ", ")))
		return

	case rules.Matched:
		profileID, err := uuid.Parse(dec.ProfileRef)
		if err != nil {
			log.Error("matched rule carries an unparseable profile ref", slog.String("profile_ref", dec.ProfileRef))
			return
		}
		if h.State == store.HostStateAmbiguous {
			// The tie is resolved; unpark before anything else.
			hh, err := st.SetHostState(ctx, h.ID, store.HostStateInspected)
			if err != nil {
				log.Error("unparking ambiguous host failed", slog.String("error", err.Error()))
				return
			}
			h = hh
		}
		switch {
		case h.DesiredProfileID == nil:
			hh, stamped, err := st.SetHostDesiredProfileIfUnset(ctx, h.ID, profileID)
			if err != nil {
				log.Error("stamping desired profile failed", slog.String("error", err.Error()))
				return
			}
			if stamped {
				h = hh
				log.Info("rule matched: desired profile stamped",
					slog.String("rule", dec.Rule.Name), slog.String("profile_id", profileID.String()))
			}
		case *h.DesiredProfileID != profileID:
			// Pending diff: rules now want a different profile than the one
			// assigned. NEVER auto-applied (docs/02 §2 — reprovisioning on
			// rule change needs explicit confirmation); surfaced via
			// POST /api/v1/rules/dry-run and this log line.
			log.Warn("pending rule diff: rules match a different profile than assigned — NOT auto-applied (see /api/v1/rules/dry-run)",
				slog.String("assigned", h.DesiredProfileID.String()),
				slog.String("rule_match", profileID.String()))
		}

	case rules.NoMatch, rules.Pinned:
		if h.State == store.HostStateAmbiguous {
			// The tie is gone (rules changed or the pin arrived); unpark.
			hh, err := st.SetHostState(ctx, h.ID, store.HostStateInspected)
			if err != nil {
				log.Error("unparking ambiguous host failed", slog.String("error", err.Error()))
				return
			}
			h = hh
		}
	}

	// (c) provision when observed "inspected" and desired != provisioned.
	// A host observed "provisioned" is deliberately not in this loop at all
	// — explicit reprovision only (docs/02 §2).
	if h.State != store.HostStateInspected || h.DesiredProfileID == nil {
		return
	}
	if h.ProvisionedProfileID != nil && *h.ProvisionedProfileID == *h.DesiredProfileID {
		return
	}
	active, err := st.CountActiveActionsByHost(ctx, h.ID)
	if err != nil || active > 0 {
		return
	}
	a, err := st.CreateAction(ctx, store.CreateActionParams{
		HostID:    h.ID,
		Type:      store.ActionTypeProvision,
		CreatedBy: ReconcilerPrincipal,
	})
	if err != nil {
		log.Error("enqueueing provision failed", slog.String("error", err.Error()))
		return
	}
	log.Info("provision enqueued", slog.String("action_id", a.ID.String()), slog.String("profile_id", h.DesiredProfileID.String()))
}

// hostInput assembles the rules.HostInput for one host from its latest
// hardware snapshot + labels + pin. Returns ok=false when the host has no
// snapshot (nothing to evaluate against).
func (r *Reconciler) hostInput(ctx context.Context, h store.Host) (rules.HostInput, bool) {
	snap, err := r.cfg.Store.GetLatestSnapshot(ctx, h.ID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			r.logger.Error("loading snapshot for rule evaluation", slog.String("host_id", h.ID.String()), slog.String("error", err.Error()))
		}
		return rules.HostInput{}, false
	}
	input, err := HostInputFromSnapshot(h, snap)
	if err != nil {
		r.logger.Error("decoding snapshot manifest", slog.String("host_id", h.ID.String()), slog.String("error", err.Error()))
		return rules.HostInput{}, false
	}
	return input, true
}

// --- shared rule-evaluation helpers (used by the dry-run API too) ------------

// ToRuleSpecs converts stored placement rules into the internal/rules
// evaluation shape: ProfileRef is the profile UUID string.
func ToRuleSpecs(stored []store.Rule) []rules.Rule {
	out := make([]rules.Rule, 0, len(stored))
	for _, sr := range stored {
		out = append(out, rules.Rule{
			ID:         sr.ID.String(),
			Name:       sr.Name,
			Priority:   sr.Priority,
			Selector:   sr.Selector,
			ProfileRef: sr.ProfileID.String(),
		})
	}
	return out
}

// HostInputFromSnapshot builds a rules.HostInput from a host row and its
// latest hardware snapshot (the manifest is the inventory.Manifest JSON the
// inspection contract fixed).
func HostInputFromSnapshot(h store.Host, snap store.Snapshot) (rules.HostInput, error) {
	var m inventory.Manifest
	if err := json.Unmarshal(snap.Manifest, &m); err != nil {
		return rules.HostInput{}, fmt.Errorf("unmarshaling snapshot manifest: %w", err)
	}
	labels := h.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	return rules.HostInput{Facts: m.Facts, Labels: labels, Pinned: h.Pinned}, nil
}
