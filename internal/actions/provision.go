package actions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/bmc"
	"github.com/shippingbytes/metallo/internal/store"
)

// Report-derived step names the API's provisioning report handler appends
// to the action's step log; the executor watches for the terminal two.
// Keeping the mapping here (next to the watcher) and using it from
// internal/api keeps the two sides in lock-step.
const (
	// StepReportPrefix prefixes every step appended from an in-guest status
	// report (docs/notes/provisioning-contract.md).
	StepReportPrefix = "report:"
	// StepReportSuccess is the terminal success report.
	StepReportSuccess = StepReportPrefix + "success"
	// StepReportFailure is the terminal failure report.
	StepReportFailure = StepReportPrefix + "failure"
)

// executeProvision runs one provision action end to end
// (docs/02-architecture.md §4, docs/notes/provisioning-contract.md server
// side). NO automatic retries: a failed provision leaves the host in
// "failed" with the full step log — a torn disk write must never be
// silently re-attempted (docs/02 §2/§4, "no silent boot loops").
func (e *Engine) executeProvision(ctx context.Context, r *run) error {
	st := e.cfg.Store

	// --- preconditions: host inspected + a desired profile ------------------
	host, err := st.GetHost(ctx, r.action.HostID)
	if err != nil {
		return r.failStep(ctx, "load-host", err)
	}
	fail := func(step string, ferr error) error {
		// Any provision failure — precondition or mid-flight — parks the
		// host in "failed" so the reconciler never re-queues it into a loop;
		// recovery is an explicit operator action.
		if _, serr := st.SetHostState(context.WithoutCancel(ctx), host.ID, store.HostStateFailed); serr != nil {
			r.log.Error("marking host failed", "error", serr.Error())
		}
		return r.failStep(ctx, step, ferr)
	}

	if host.InspectedAt == nil {
		return fail("preconditions", errors.New("host has never been inspected — provisioning requires facts"))
	}
	if host.DesiredProfileID == nil {
		return fail("preconditions", errors.New("host has no desired profile"))
	}
	// The reconciler only ever provisions hosts observed as "inspected";
	// operator-created actions (POST /api/v1/hosts/{id}/actions) may also
	// reprovision hosts in "provisioned" or "failed" — that POST is the
	// explicit confirmation docs/02 §2 requires.
	allowed := map[string]bool{store.HostStateInspected: true}
	if r.action.CreatedBy != ReconcilerPrincipal {
		allowed[store.HostStateProvisioned] = true
		allowed[store.HostStateFailed] = true
	}
	if !allowed[host.State] {
		return fail("preconditions", fmt.Errorf("host state %q does not allow provisioning (created_by %q)", host.State, r.action.CreatedBy))
	}
	profile, err := st.GetProfile(ctx, *host.DesiredProfileID)
	if err != nil {
		return fail("preconditions", fmt.Errorf("desired profile %s: %w", host.DesiredProfileID, err))
	}
	r.step(ctx, "preconditions", fmt.Sprintf("host %s (state %s) -> profile %q (image %s)", host.ID, host.State, profile.Name, profile.ImageURL))

	if _, err := st.SetHostState(ctx, host.ID, store.HostStateProvisioning); err != nil {
		return fail("set-state", err)
	}

	// --- boot token ----------------------------------------------------------
	// One token authenticates everything this action's guest does: status
	// report POSTs (X-Metallo-Token, checked against the hash stored on
	// the action row) and the seed tar fetch (token-in-URL — the agent only
	// sends the header on POSTs, so GET auth is possession of the token).
	token, err := randSecret(24)
	if err != nil {
		return fail("mint-token", err)
	}
	if _, err := st.SetActionToken(ctx, r.action.ID, token); err != nil {
		return fail("mint-token", err)
	}
	r.step(ctx, "mint-token", "per-action boot token minted (hash stored on action)")

	// --- render + package the NoCloud seed -----------------------------------
	var seedPath string
	var seedArg string
	if strings.TrimSpace(profile.SeedUserData) != "" {
		userData, err := RenderSeedUserData(profile.SeedUserData, host)
		if err != nil {
			return fail("render-seed", err)
		}
		tarBytes, err := PackageSeedTar(userData, host)
		if err != nil {
			return fail("render-seed", err)
		}
		seedPath = filepath.Join(e.cfg.WorkDir, fmt.Sprintf("provision-%s-seed.tar", r.action.ID))
		if err := os.WriteFile(seedPath, tarBytes, 0o600); err != nil {
			return fail("render-seed", err)
		}
		// Relative URL: the agent resolves it against metallo.server
		// (= ExternalURL), keeping one base for everything guest-side.
		seedArg = "/boot/" + token + "/seed.tar"
		r.step(ctx, "render-seed", fmt.Sprintf("user-data rendered (%d bytes), seed tar packaged", len(userData)))
	} else {
		r.step(ctx, "render-seed", "profile has no seed_user_data — skipping NoCloud seed")
	}

	// --- build + publish the provisioning ISO --------------------------------
	extra := fmt.Sprintf("metallo.mode=provision metallo.image=%s metallo.image_sha256=%s metallo.report=/api/v1/provisions/%s/status metallo.reboot_delay=%d",
		profile.ImageURL, strings.ToLower(profile.ImageSHA256), r.action.ID, e.cfg.RebootDelaySeconds)
	if seedArg != "" {
		extra += " metallo.seed=" + seedArg
	}
	isoPath := filepath.Join(e.cfg.WorkDir, fmt.Sprintf("provision-%s.iso", r.action.ID))
	if err := e.buildISO(ctx, isoPath, token, extra); err != nil {
		return fail("build-iso", err)
	}
	r.step(ctx, "build-iso", isoPath)

	e.assets.register(token, isoPath, seedPath)
	defer e.assets.unregister(token)
	isoURL := e.cfg.LocalURL + "/boot/" + token + "/boot.iso"
	r.step(ctx, "publish-assets", "iso + seed published under the action token")

	// --- BMC choreography: boot the provisioning ramdisk ---------------------
	conn, err := e.connectBMC(ctx, host)
	if err != nil {
		return fail("bmc-connect", err)
	}
	defer conn.Close()
	if err := e.bootFromISO(ctx, conn, host.SystemID, isoURL); err != nil {
		return fail("bmc-boot", err)
	}
	r.step(ctx, "bmc-boot", "virtual media inserted, boot override cd (once), powered on")

	// --- await the terminal in-guest status report ---------------------------
	terminal, err := e.awaitTerminalReport(ctx, r.action.ID)
	if err != nil {
		_ = conn.EjectVirtualMedia(context.WithoutCancel(ctx), host.SystemID)
		return fail("await-report", err)
	}
	if terminal.step == StepReportFailure {
		// The agent has already powered the host off (contract's failure
		// signal). Eject so the operator can retry cleanly.
		_ = conn.EjectVirtualMedia(context.WithoutCancel(ctx), host.SystemID)
		return fail("await-report", fmt.Errorf("agent reported failure: %s", terminal.detail))
	}
	r.step(ctx, "await-report", "agent reported success: "+terminal.detail)

	// --- flip boot config: eject -> boot disk -> power on --------------------
	// THE measured sushy quirk (docs/notes/provisioning-contract.md,
	// hack/e2e/provision-e2e.sh "REBOOT NOTE"): sushy-tools 2.2.0 ignores
	// BootSourceOverrideEnabled=Once and applies media/boot changes only to
	// the *persistent* libvirt config — an in-place guest reboot would boot
	// the ISO again. The agent's success report is therefore our cue to
	// eject the media and set boot-to-disk inside its metallo.reboot_delay
	// window; the lab additionally defines nodes with on_reboot=destroy so
	// the agent's reboot parks the domain off and we power it back on below.
	// On spec-compliant BMCs the one-shot Cd override has already expired,
	// so this sequence is a harmless no-op belt-and-braces.
	if err := conn.EjectVirtualMedia(ctx, host.SystemID); err != nil {
		return fail("finalize-boot", fmt.Errorf("eject virtual media: %w", err))
	}
	if err := conn.SetBootOverride(ctx, host.SystemID, bmc.BootDisk, false); err != nil {
		return fail("finalize-boot", fmt.Errorf("set boot override disk: %w", err))
	}
	r.step(ctx, "finalize-boot", "virtual media ejected, boot override -> disk (sushy-quirk choreography; no-op on Once-honoring BMCs)")

	// Wait for the agent's reboot to take effect. Two BMC behaviors:
	//   - quirky lab (on_reboot=destroy): the domain parks "Off" -> we
	//     power it on for its first boot from disk;
	//   - real BMC honoring Once: the host reboots in place and stays
	//     "On" -> nothing to do.
	parked, err := e.awaitPowerState(ctx, conn, host.SystemID, "Off", 2*time.Minute)
	if err != nil {
		return fail("first-boot", err)
	}
	if parked {
		if err := conn.PowerOn(ctx, host.SystemID); err != nil {
			return fail("first-boot", fmt.Errorf("power on for first boot: %w", err))
		}
		r.step(ctx, "first-boot", "domain parked off after agent reboot; powered on for first boot from disk")
	} else {
		r.step(ctx, "first-boot", "host rebooted in place (no park observed) — first boot from disk in flight")
	}

	// --- verify boot-from-disk ----------------------------------------------
	on, err := e.awaitPowerState(ctx, conn, host.SystemID, "On", 2*time.Minute)
	if err != nil {
		return fail("verify-boot", err)
	}
	if !on {
		return fail("verify-boot", errors.New("host did not reach power state On within 2m of first boot"))
	}
	status, err := conn.ReadBootStatus(ctx, host.SystemID)
	if err != nil {
		return fail("verify-boot", err)
	}
	if !strings.EqualFold(status.PowerState, "On") {
		return fail("verify-boot", fmt.Errorf("host is %q after first-boot power on, want On", status.PowerState))
	}
	if status.MediaInserted {
		return fail("verify-boot", errors.New("virtual media still inserted after eject — host may boot the ISO again"))
	}
	if strings.EqualFold(status.OverrideTarget, "Cd") {
		return fail("verify-boot", errors.New("boot override still targets Cd"))
	}
	r.step(ctx, "verify-boot", fmt.Sprintf("power=%s boot_override=%s media_inserted=%v — booted from disk", status.PowerState, orNone(status.OverrideTarget), status.MediaInserted))

	// --- host provisioned ----------------------------------------------------
	if _, err := st.MarkHostProvisioned(ctx, host.ID, profile.ID); err != nil {
		return fail("record-result", err)
	}
	r.step(ctx, "record-result", fmt.Sprintf("host provisioned with profile %q (%s)", profile.Name, profile.ID))
	return nil
}

// terminalReport is what awaitTerminalReport extracts from the action's
// step log.
type terminalReport struct {
	step   string // StepReportSuccess or StepReportFailure
	detail string
}

// awaitTerminalReport polls the action's own append-only step log for the
// terminal report step the API's report handler appends
// (POST /api/v1/provisions/{id}/status). Coordinating through the persisted
// log — not an in-process channel — keeps the engine restartable and
// multi-replica-safe for free.
func (e *Engine) awaitTerminalReport(ctx context.Context, actionID uuid.UUID) (terminalReport, error) {
	deadline := time.Now().Add(e.cfg.ProvisionTimeout)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		a, err := e.cfg.Store.GetAction(ctx, actionID)
		if err == nil {
			for _, s := range a.Steps {
				if s.Step == StepReportSuccess || s.Step == StepReportFailure {
					return terminalReport{step: s.Step, detail: s.Detail}, nil
				}
			}
		} else if ctx.Err() == nil {
			e.logger.Warn("await-report poll error", "error", err.Error())
		}
		if time.Now().After(deadline) {
			return terminalReport{}, fmt.Errorf("no terminal status report after %s", e.cfg.ProvisionTimeout)
		}
		select {
		case <-ctx.Done():
			return terminalReport{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

// awaitPowerState polls the BMC until the power state equals want
// (case-insensitive). Returns (true, nil) when reached, (false, nil) on
// timeout — some callers treat "never reached" as an acceptable branch
// (e.g. no park on a spec-compliant BMC), so the timeout is not an error;
// only ctx cancellation is.
func (e *Engine) awaitPowerState(ctx context.Context, conn *bmc.Connection, systemID, want string, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		state, err := conn.PowerState(ctx, systemID)
		if err == nil && strings.EqualFold(state, want) {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-ticker.C:
		}
	}
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
