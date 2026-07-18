package bmc

import (
	"context"
	"fmt"
	"net/url"
	"time"

	bmclib "github.com/bmc-toolbox/bmclib/v2"
)

// BMClibReport captures what bmclib could do against one endpoint, plus every
// friction point encountered. It exists to make the Phase 0 adopt/reject
// evaluation (docs/03 Phase 0, docs/04 §6) reproducible in code rather than
// a one-off manual test. The discovery scanner does NOT use bmclib for its
// data path — see docs/notes/phase0-bmclib.md for the verdict and why.
type BMClibReport struct {
	Endpoint   string   `json:"endpoint"`
	Opened     bool     `json:"opened"`
	PowerState string   `json:"power_state,omitempty"`
	Inventory  *System  `json:"inventory,omitempty"`
	Notes      []string `json:"notes"`
	Err        string   `json:"error,omitempty"`
}

// EvaluateBMClib opens a bmclib client against a full Redfish endpoint URL
// (scheme://host:port) and attempts power-state + inventory, recording the
// workarounds bmclib needs. It is deliberately best-effort: any failure is
// captured in the report, never returned as a hard error, so a scan can run
// the evaluation opportunistically without aborting.
func EvaluateBMClib(ctx context.Context, endpoint, user, pass string, timeout time.Duration) BMClibReport {
	rep := BMClibReport{Endpoint: endpoint, Notes: []string{}}

	u, err := url.Parse(endpoint)
	if err != nil {
		rep.Err = fmt.Sprintf("parse endpoint: %v", err)
		return rep
	}

	// FRICTION 1: bmclib's redfish wrapper defaults every host to https and
	// offers no scheme option. Reaching sushy's plain-HTTP endpoint requires
	// smuggling the scheme into the host string; the port is passed
	// separately via WithRedfishPort and appended as ":port".
	host := u.Scheme + "://" + u.Hostname()
	if u.Scheme == "http" {
		rep.Notes = append(rep.Notes, "workaround: prefixed host with http:// scheme (bmclib defaults to https, no scheme option)")
	}

	opts := []bmclib.Option{
		// FRICTION 2: sushy rejects Redfish session creation, so bmclib's
		// default token auth fails; must force basic auth explicitly.
		bmclib.WithRedfishUseBasicAuth(true),
		// Bound each provider probe so a host without IPMI/vendor APIs does
		// not stall the whole Open behind driver compatibility checks.
		bmclib.WithPerProviderTimeout(timeout),
	}
	if p := u.Port(); p != "" {
		opts = append(opts, bmclib.WithRedfishPort(p))
	}
	rep.Notes = append(rep.Notes, "workaround: forced WithRedfishUseBasicAuth(true) — sushy rejects Redfish sessions")

	cl := bmclib.NewClient(host, user, pass, opts...)

	openCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := cl.Open(openCtx); err != nil {
		// FRICTION 3: Open runs compatibility probes across ALL registered
		// providers (redfish, ipmitool, vendor APIs, AMT...) — noisy and
		// slow on a plain Redfish host.
		rep.Err = fmt.Sprintf("open: %v", err)
		rep.Notes = append(rep.Notes, "bmclib Open probes every registered provider (redfish + ipmi + vendor) — noise on a Redfish-only host")
		return rep
	}
	rep.Opened = true
	defer func() { _ = cl.Close(context.Background()) }()

	if ps, err := cl.GetPowerState(ctx); err == nil {
		rep.PowerState = ps
	} else {
		rep.Notes = append(rep.Notes, fmt.Sprintf("GetPowerState failed: %v", err))
	}

	// FRICTION 4 (the load-bearing one): Inventory returns a single
	// common.Device — bmclib models host == one BMC == one system. It cannot
	// express the endpoint→[]System shape an aggregator (or the 3-VM sushy
	// lab) presents; it collapses to whichever system it walked.
	dev, err := cl.Inventory(ctx)
	if err != nil {
		rep.Notes = append(rep.Notes, fmt.Sprintf("Inventory failed: %v (bmclib inventory is one-device; aggregator endpoints don't fit)", err))
		return rep
	}
	if dev != nil {
		inv := &System{
			Vendor: dev.Vendor,
			Model:  dev.Model,
			Serial: dev.Serial,
		}
		if dev.BMC != nil && dev.BMC.Firmware != nil {
			inv.BMCFirmware = dev.BMC.Firmware.Installed
		}
		rep.Inventory = inv
	}
	rep.Notes = append(rep.Notes, "bmclib Inventory returns ONE common.Device — cannot represent endpoint→N systems (aggregator model mismatch)")
	return rep
}
