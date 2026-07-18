package discovery

// This file implements the out-of-band discovery pipeline: CIDR/host sweeps,
// unauthenticated Redfish ServiceRoot probing, the ordered credential ladder,
// and enumeration of the Systems (and their managing BMCs) behind each
// endpoint. The data model is endpoint→[]System: a real BMC exposes one system
// per endpoint, an aggregator (or the sushy-tools lab) exposes many behind one.
// See docs/02-architecture.md §3 and docs/04-build-vs-reuse.md §5 item 1 (the
// package doc lives in doc.go).

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gianarb/prospect/internal/bmc"
)

// DefaultPorts are tried for a target that does not pin a port.
var DefaultPorts = []int{443, 8000, 8443}

// DefaultTimeout bounds a single probe (dial + TLS + HTTP).
const DefaultTimeout = 5 * time.Second

// Credential is one entry in the ordered ladder tried at discovery.
type Credential struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Config drives a scan.
type Config struct {
	// Targets are CIDRs ("10.0.0.0/24") and/or host[:port] entries.
	Targets []string
	// Ports to try for targets without an explicit port (default DefaultPorts).
	Ports []int
	// Credentials are tried in order; the first that authenticates wins.
	Credentials []Credential
	// Concurrency caps in-flight probes (default: number of expanded targets,
	// clamped).
	Concurrency int
	// Timeout per probe (default DefaultTimeout).
	Timeout time.Duration
	// RunBMClibEval additionally runs the bmclib evaluation against every
	// discovered endpoint and attaches its report (off by default; the scan
	// data path is gofish-direct).
	RunBMClibEval bool
}

// Endpoint is a discovered Redfish service and the Systems behind it.
type Endpoint struct {
	Addr                   string            `json:"addr"`
	Scheme                 string            `json:"scheme"`
	RedfishVersion         string            `json:"redfish_version"`
	WorkingCredentialIndex int               `json:"working_credential_index"`
	Systems                []bmc.System      `json:"systems"`
	Notes                  []string          `json:"notes,omitempty"`
	Errors                 []string          `json:"errors,omitempty"`
	BMClib                 *bmc.BMClibReport `json:"bmclib_eval,omitempty"`
}

// Result is the outcome of a scan.
type Result struct {
	Endpoints    []Endpoint `json:"endpoints"`
	Unreachable  []string   `json:"unreachable,omitempty"`
	TargetsTried int        `json:"targets_tried"`
}

// target is one concrete (host, port) to probe.
type target struct {
	host string
	port int
}

func (t target) addr() string { return net.JoinHostPort(t.host, strconv.Itoa(t.port)) }

// Scan expands the configured targets and probes each concurrently, returning
// every discovered endpoint. It respects context cancellation.
func Scan(ctx context.Context, cfg Config) (*Result, error) {
	ports := cfg.Ports
	if len(ports) == 0 {
		ports = DefaultPorts
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	targets, err := expandTargets(cfg.Targets, ports)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("no targets to scan")
	}

	concurrency := cfg.Concurrency
	if concurrency <= 0 || concurrency > len(targets) {
		concurrency = len(targets)
	}

	type outcome struct {
		ep          *Endpoint
		unreachable string
	}
	results := make(chan outcome, len(targets))
	sem := make(chan struct{}, concurrency)

	for _, t := range targets {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case sem <- struct{}{}:
		}
		go func(t target) {
			defer func() { <-sem }()
			ep := probeTarget(ctx, t, cfg.Credentials, timeout, cfg.RunBMClibEval)
			if ep == nil {
				results <- outcome{unreachable: t.addr()}
				return
			}
			results <- outcome{ep: ep}
		}(t)
	}

	res := &Result{TargetsTried: len(targets)}
	for i := 0; i < len(targets); i++ {
		o := <-results
		if o.ep != nil {
			res.Endpoints = append(res.Endpoints, *o.ep)
		} else if o.unreachable != "" {
			res.Unreachable = append(res.Unreachable, o.unreachable)
		}
	}

	sort.Slice(res.Endpoints, func(i, j int) bool { return res.Endpoints[i].Addr < res.Endpoints[j].Addr })
	sort.Strings(res.Unreachable)
	return res, nil
}

// schemesFor returns the scheme probe order for a port: https-first for
// TLS-ish ports, but always try both since BMCs vary.
func schemesFor(port int) []string {
	if port == 80 || port == 8000 {
		return []string{"http", "https"}
	}
	return []string{"https", "http"}
}

// probeTarget runs the full pipeline for one (host, port). Returns nil when
// the target is not a reachable Redfish endpoint (dead TCP or no service root).
func probeTarget(ctx context.Context, t target, creds []Credential, timeout time.Duration, runBMClib bool) *Endpoint {
	// Stage 1: cheap TCP dial to fail fast on dead hosts.
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", t.addr())
	if err != nil {
		return nil
	}
	_ = conn.Close()

	// Stage 2: unauthenticated ServiceRoot probe, scheme fallback.
	var (
		root   *bmc.ServiceRoot
		scheme string
	)
	for _, s := range schemesFor(t.port) {
		r, perr := bmc.Probe(ctx, bmc.ConnectConfig{
			Endpoint: s + "://" + t.addr(),
			Insecure: true,
			Timeout:  timeout,
		})
		if perr == nil && r != nil {
			root, scheme = r, s
			break
		}
	}
	if root == nil {
		// TCP was open but no Redfish service root — not our endpoint.
		return nil
	}

	ep := &Endpoint{
		Addr:                   t.addr(),
		Scheme:                 scheme,
		RedfishVersion:         root.RedfishVersion,
		WorkingCredentialIndex: -1,
	}
	endpointURL := scheme + "://" + t.addr()

	// Stage 3: credential ladder — first credential that enumerates wins.
	if len(creds) == 0 {
		ep.Errors = append(ep.Errors, "no credentials supplied; ServiceRoot probed but Systems not walked")
		return ep
	}

	for i, c := range creds {
		conn, cerr := bmc.Connect(ctx, bmc.ConnectConfig{
			Endpoint: endpointURL,
			Username: c.Username,
			Password: c.Password,
			Insecure: true,
			Timeout:  timeout,
		})
		if cerr != nil {
			if isAuthError(cerr) {
				continue // credential rejected — try the next one quietly.
			}
			ep.Errors = append(ep.Errors, fmt.Sprintf("credential[%d] connect failed: %v", i, cerr))
			continue
		}
		systems, notes, eerr := conn.EnumerateSystems(ctx)
		conn.Close()
		if eerr != nil {
			// With HTTP basic auth against an unauthenticated ServiceRoot, a
			// bad credential is only revealed at the first protected walk —
			// treat that 401 as a credential rejection, not an endpoint fault.
			if isAuthError(eerr) {
				continue
			}
			ep.Errors = append(ep.Errors, fmt.Sprintf("credential[%d] enumeration failed: %v", i, eerr))
			continue
		}
		ep.WorkingCredentialIndex = i
		ep.Systems = systems
		ep.Notes = append(ep.Notes, notes...)
		if runBMClib {
			rep := bmc.EvaluateBMClib(ctx, endpointURL, c.Username, c.Password, timeout)
			ep.BMClib = &rep
		}
		return ep
	}

	ep.Errors = append(ep.Errors, fmt.Sprintf("no working credential among %d tried", len(creds)))
	return ep
}

// isAuthError reports whether err looks like an authentication rejection
// (HTTP 401 / bad credentials). Redfish services surface this at the first
// protected resource, so the credential ladder uses it to move on cleanly.
func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "401") ||
		strings.Contains(s, "unauthorized") ||
		strings.Contains(s, "incorrect username or password")
}
