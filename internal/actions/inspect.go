package actions

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/shippingbytes/metallo/internal/store"
)

// inspectAttempts bounds retries for the inspect executor: an inspection is
// read-only in-band work, so one automatic retry is safe and useful (vmedia
// boots do flake). Provisioning gets NO automatic retries — see
// executeProvision (docs/02-architecture.md §4: "never silently retried
// into a boot loop").
const inspectAttempts = 2

// executeInspect runs one inspect action: mint a single-use inspection
// token, build the inspection ISO around it, boot the host from it via the
// BMC, and wait for the manifest to land (which internal/inventory records
// by flipping the host's inspected_at/state). The manifest's arrival — not
// power state — is the success signal.
func (e *Engine) executeInspect(ctx context.Context, r *run) error {
	host, err := e.cfg.Store.GetHost(ctx, r.action.HostID)
	if err != nil {
		return r.failStep(ctx, "load-host", err)
	}

	var lastErr error
	for attempt := 1; attempt <= inspectAttempts; attempt++ {
		if attempt > 1 {
			r.step(ctx, "retry", fmt.Sprintf("attempt %d of %d after: %v", attempt, inspectAttempts, lastErr))
		}
		if lastErr = e.inspectOnce(ctx, r, host, attempt); lastErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			break // shutdown, not a real attempt outcome
		}
	}
	return lastErr
}

func (e *Engine) inspectOnce(ctx context.Context, r *run, host store.Host, attempt int) error {
	started := time.Now()

	// 1. Mint the single-use inspection token
	// (docs/notes/inspection-contract.md) — it authorizes exactly one
	// POST /api/v1/inspections and is audited under its creator.
	token, err := randSecret(24)
	if err != nil {
		return r.failStep(ctx, "mint-token", err)
	}
	tok, err := e.cfg.Store.CreateInspectionToken(ctx, token, "action-engine:"+r.action.ID.String(), e.cfg.InspectTokenTTL)
	if err != nil {
		return r.failStep(ctx, "mint-token", err)
	}
	r.step(ctx, "mint-token", fmt.Sprintf("inspection token %s (expires %s)", tok.ID, tok.ExpiresAt.Format(time.RFC3339)))

	// 2. Build the inspection ISO with server URL + token on the cmdline.
	isoPath := filepath.Join(e.cfg.WorkDir, fmt.Sprintf("inspect-%s-a%d.iso", r.action.ID, attempt))
	if err := e.buildISO(ctx, isoPath, token, ""); err != nil {
		return r.failStep(ctx, "build-iso", err)
	}
	r.step(ctx, "build-iso", isoPath)

	// 3. Publish it for the BMC to fetch.
	secret, err := randSecret(16)
	if err != nil {
		return r.failStep(ctx, "publish-iso", err)
	}
	e.assets.register(secret, isoPath, "")
	defer e.assets.unregister(secret)
	isoURL := e.cfg.LocalURL + "/boot/" + secret + "/boot.iso"
	r.step(ctx, "publish-iso", isoURL)

	// 4. BMC choreography: vmedia insert, one-shot Cd, power on.
	conn, err := e.connectBMC(ctx, host)
	if err != nil {
		return r.failStep(ctx, "bmc-connect", err)
	}
	defer conn.Close()
	if err := e.bootFromISO(ctx, conn, host.SystemID, isoURL); err != nil {
		return r.failStep(ctx, "bmc-boot", err)
	}
	r.step(ctx, "bmc-boot", "virtual media inserted, boot override cd (once), powered on")

	// 5. Await the manifest: the ramdisk agent POSTs to
	// /api/v1/inspections and inventory flips the host's inspected_at.
	if err := e.awaitInspection(ctx, host.ID, started); err != nil {
		// Best-effort cleanup so a retry starts from a clean slot.
		_ = conn.EjectVirtualMedia(context.WithoutCancel(ctx), host.SystemID)
		return r.failStep(ctx, "await-manifest", err)
	}
	r.step(ctx, "await-manifest", fmt.Sprintf("manifest recorded after %s", time.Since(started).Round(time.Second)))

	// 6. Eject the media (the agent has powered the host off).
	if err := conn.EjectVirtualMedia(ctx, host.SystemID); err != nil {
		// Non-fatal: the next boot dance re-inserts over it.
		r.step(ctx, "eject", "WARNING: "+err.Error())
	} else {
		r.step(ctx, "eject", "virtual media ejected")
	}
	return nil
}

// awaitInspection polls the host row until inspected_at advances past
// started, or the engine's inspect timeout elapses.
func (e *Engine) awaitInspection(ctx context.Context, hostID uuid.UUID, started time.Time) error {
	deadline := time.Now().Add(e.cfg.InspectTimeout)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		h, err := e.cfg.Store.GetHost(ctx, hostID)
		if err == nil && h.InspectedAt != nil && h.InspectedAt.After(started) {
			return nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			// Transient DB trouble: keep polling until the deadline.
			e.logger.Warn("await-manifest poll error", "error", err.Error())
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no inspection manifest after %s", e.cfg.InspectTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
