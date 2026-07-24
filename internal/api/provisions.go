package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/actions"
	"github.com/shippingbytes/metallo/internal/store"
)

// provisionReport is the in-guest status report of
// docs/notes/provisioning-contract.md (BINDING) — the schema the ramdisk
// agent POSTs to metallo.report. Field names match the contract exactly.
type provisionReport struct {
	SchemaVersion int    `json:"schema_version"`
	SystemUUID    string `json:"system_uuid"`
	Phase         string `json:"phase"` // start | step | success | failure
	Step          string `json:"step,omitempty"`
	Message       string `json:"message,omitempty"`
	Error         string `json:"error,omitempty"`
	TargetDisk    string `json:"target_disk,omitempty"`
	ImageSHA256   string `json:"image_sha256,omitempty"`
	BytesWritten  int64  `json:"bytes_written,omitempty"`
	Timestamp     string `json:"timestamp,omitempty"`
}

// provisionReportHandler handles POST /api/v1/provisions/{id}/status — the
// real receiver behind the contract's metallo.report URL (previously
// played by hack/e2e/provision_stub.py). Authentication is the per-action
// boot token in X-Metallo-Token, validated against the hash stored on the
// action row: multi-use for the lifetime of the action (one provision emits
// start -> steps -> terminal), independent of OIDC (the ramdisk has no user
// identity). Each accepted report is appended to the action's step log as
// "report:<phase>[:<step>]"; the executor watches that log for the terminal
// entry (actions.StepReportSuccess / StepReportFailure).
//
// Responses per the contract: any 2xx = accepted; the agent ignores the
// body. Reports are best-effort on the agent side, so this handler is
// deliberately tolerant — it only 401s bad tokens and 400s unparseable
// bodies.
func provisionReportHandler(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.Store == nil {
			writeError(w, http.StatusInternalServerError, "store not wired")
			return
		}
		actionID, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid action id")
			return
		}

		token := strings.TrimSpace(r.Header.Get("X-Metallo-Token"))
		if token == "" {
			writeError(w, http.StatusUnauthorized, "provisioning token required (X-Metallo-Token)")
			return
		}
		action, err := cfg.Store.AuthenticateAction(r.Context(), actionID, token)
		if err != nil {
			if errors.Is(err, store.ErrActionTokenInvalid) {
				writeError(w, http.StatusUnauthorized, "invalid provisioning token")
				return
			}
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}

		var rep provisionReport
		if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
			writeError(w, http.StatusBadRequest, "decoding report: "+err.Error())
			return
		}
		if rep.SchemaVersion != 1 {
			writeError(w, http.StatusBadRequest, "unsupported schema_version")
			return
		}

		stepName, detail := reportStepEntry(rep)
		if _, err := cfg.Store.AppendActionStep(r.Context(), action.ID, stepName, detail); err != nil {
			writeError(w, http.StatusInternalServerError, "recording report: "+err.Error())
			return
		}

		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

// reportStepEntry maps one contract report onto a step-log entry. The step
// name encodes the phase (and, for phase=step, the agent's step name); the
// detail line carries the human-facing progress data.
func reportStepEntry(rep provisionReport) (step, detail string) {
	switch rep.Phase {
	case "success":
		step = actions.StepReportSuccess
	case "failure":
		step = actions.StepReportFailure
	case "step":
		step = actions.StepReportPrefix + "step:" + rep.Step
	default:
		step = actions.StepReportPrefix + rep.Phase
	}

	var parts []string
	if rep.Message != "" {
		parts = append(parts, rep.Message)
	}
	if rep.Error != "" {
		parts = append(parts, "error: "+rep.Error)
	}
	if rep.TargetDisk != "" {
		parts = append(parts, "disk="+rep.TargetDisk)
	}
	if rep.BytesWritten > 0 {
		parts = append(parts, fmt.Sprintf("bytes_written=%d", rep.BytesWritten))
	}
	if rep.ImageSHA256 != "" {
		parts = append(parts, "sha256="+rep.ImageSHA256)
	}
	if rep.SystemUUID != "" {
		parts = append(parts, "system_uuid="+rep.SystemUUID)
	}
	return step, strings.Join(parts, " | ")
}
