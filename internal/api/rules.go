package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/actions"
	"github.com/shippingbytes/metallo/internal/auth"
	"github.com/shippingbytes/metallo/internal/rules"
	"github.com/shippingbytes/metallo/internal/store"
)

// ruleRequest is the body of POST/PUT /api/v1/rules[/{id}].
type ruleRequest struct {
	Name      string `json:"name"`
	Priority  int    `json:"priority"`
	Selector  string `json:"selector"`
	ProfileID string `json:"profile_id"`
}

// ErrInvalidRule wraps rule validation failures (400s) — including CEL
// compile errors, whose message carries cel-go's own diagnostics.
var ErrInvalidRule = errors.New("invalid rule")

// validateRule compiles the selector with internal/rules.Compile — the
// binding write-path validation: a rule that doesn't compile is never
// stored (task: "selector compile-validated, 400 with CEL error on bad").
func validateRule(p store.RuleParams) error {
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidRule)
	}
	if strings.TrimSpace(p.Selector) == "" {
		return fmt.Errorf("%w: selector is required", ErrInvalidRule)
	}
	if _, err := rules.Compile(rules.Rule{Name: p.Name, Selector: p.Selector, ProfileRef: p.ProfileID.String()}); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRule, err)
	}
	return nil
}

// CreateRule validates (CEL compile + profile existence) and stores a
// placement rule — the shared code path for POST /api/v1/rules and the UI's
// rule form.
func CreateRule(ctx context.Context, cfg Config, p store.RuleParams) (store.Rule, error) {
	if cfg.Store == nil {
		return store.Rule{}, ErrStoreNotWired
	}
	if err := validateRule(p); err != nil {
		return store.Rule{}, err
	}
	if _, err := cfg.Store.GetProfile(ctx, p.ProfileID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Rule{}, fmt.Errorf("%w: profile %s does not exist", ErrInvalidRule, p.ProfileID)
		}
		return store.Rule{}, err
	}
	rule, err := cfg.Store.CreateRule(ctx, p)
	if err != nil {
		return store.Rule{}, err
	}
	// Audit: identity, name, priority, target profile — the selector text is
	// operator-authored config, safe and useful to record.
	if detail, mErr := json.Marshal(map[string]any{
		"rule_id": rule.ID, "name": rule.Name, "priority": rule.Priority, "profile_id": rule.ProfileID,
	}); mErr == nil {
		auth.SetAuditDetail(ctx, detail)
	}
	return rule, nil
}

func listRulesHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}
		ruleList, err := cfg.Store.ListRules(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "listing rules: "+err.Error())
			return
		}
		if ruleList == nil {
			ruleList = []store.Rule{}
		}
		writeJSON(w, http.StatusOK, ruleList)
	}
}

func createRuleHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := decodeRuleRequest(r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		rule, err := CreateRule(r.Context(), cfg, p)
		if err != nil {
			writeError(w, statusForWriteErr(err), err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, rule)
	}
}

func getRuleHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		rule, err := cfg.Store.GetRule(r.Context(), id)
		if err != nil {
			writeStoreError(w, err, "rule")
			return
		}
		writeJSON(w, http.StatusOK, rule)
	}
}

func updateRuleHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		p, err := decodeRuleRequest(r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := validateRule(p); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		rule, err := cfg.Store.UpdateRule(r.Context(), id, p)
		if err != nil {
			writeStoreError(w, err, "rule")
			return
		}
		if detail, mErr := json.Marshal(map[string]any{
			"rule_id": rule.ID, "name": rule.Name, "priority": rule.Priority, "profile_id": rule.ProfileID,
		}); mErr == nil {
			auth.SetAuditDetail(r.Context(), detail)
		}
		writeJSON(w, http.StatusOK, rule)
	}
}

func deleteRuleHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseIDParam(w, r)
		if !ok {
			return
		}
		if err := cfg.Store.DeleteRule(r.Context(), id); err != nil {
			writeStoreError(w, err, "rule")
			return
		}
		if detail, mErr := json.Marshal(map[string]any{"rule_id": id}); mErr == nil {
			auth.SetAuditDetail(r.Context(), detail)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// RunRulesDryRun evaluates the stored rule set over the whole fleet without
// writing anything — the "this would reprovision N hosts" surface
// (docs/02-architecture.md §2). Shared by POST /api/v1/rules/dry-run and
// the UI's dry-run panel.
func RunRulesDryRun(ctx context.Context, cfg Config) (actions.DryRunResult, error) {
	if cfg.Store == nil {
		return actions.DryRunResult{}, ErrStoreNotWired
	}
	return actions.DryRun(ctx, cfg.Store, nil)
}

// dryRunRulesHandler handles POST /api/v1/rules/dry-run. POST (not GET)
// because it evaluates the fleet on demand; it is still read-only and its
// audit entry records only that a dry-run was requested.
func dryRunRulesHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		res, err := RunRulesDryRun(r.Context(), cfg)
		if err != nil {
			writeError(w, statusForWriteErr(err), err.Error())
			return
		}
		if detail, mErr := json.Marshal(map[string]any{"counts": res.Counts}); mErr == nil {
			auth.SetAuditDetail(r.Context(), detail)
		}
		writeJSON(w, http.StatusOK, res)
	}
}

func decodeRuleRequest(r *http.Request) (store.RuleParams, error) {
	var req ruleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return store.RuleParams{}, fmt.Errorf("decoding request body: %w", err)
	}
	profileID, err := uuid.Parse(strings.TrimSpace(req.ProfileID))
	if err != nil {
		return store.RuleParams{}, fmt.Errorf("%w: profile_id must be a profile UUID: %v", ErrInvalidRule, err)
	}
	return store.RuleParams{
		Name:      req.Name,
		Priority:  req.Priority,
		Selector:  req.Selector,
		ProfileID: profileID,
	}, nil
}
