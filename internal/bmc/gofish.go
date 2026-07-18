package bmc

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"time"

	"github.com/stmcginnis/gofish"
	"github.com/stmcginnis/gofish/redfish"
)

// ConnectConfig configures a single Redfish connection attempt against one
// endpoint (a full base URL, scheme included).
type ConnectConfig struct {
	// Endpoint is the base URL, e.g. "http://10.0.0.5:443".
	Endpoint string
	// Username is empty for an unauthenticated ServiceRoot probe.
	Username string
	// Password pairs with Username.
	Password string
	// Insecure skips TLS certificate verification — BMCs ship self-signed
	// certs, so discovery must not verify them.
	Insecure bool
	// Timeout bounds the whole connection (dial + TLS + HTTP).
	Timeout time.Duration
}

// httpClient builds a per-attempt client. Keep-alives are disabled so a
// bounded scan does not leak sockets across thousands of targets.
func httpClient(insecure bool, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig:     &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec // BMCs ship self-signed certs; OOB discovery cannot verify them
			TLSHandshakeTimeout: timeout,
			DisableKeepAlives:   true,
		},
	}
}

// Probe performs an unauthenticated GET of the Redfish service root. A
// non-empty RedfishVersion is how we positively identify a Redfish endpoint
// (docs/02-architecture.md §3, §10 riskiest-assumption #2).
func Probe(ctx context.Context, cfg ConnectConfig) (*ServiceRoot, error) {
	api, err := gofish.ConnectContext(ctx, gofish.ClientConfig{
		Endpoint:   cfg.Endpoint,
		Insecure:   cfg.Insecure,
		HTTPClient: httpClient(cfg.Insecure, cfg.Timeout),
	})
	if err != nil {
		return nil, err
	}
	defer api.Logout()

	svc := api.Service
	if svc == nil || svc.RedfishVersion == "" {
		return nil, fmt.Errorf("no redfish service root at %s", cfg.Endpoint)
	}
	return &ServiceRoot{
		RedfishVersion: svc.RedfishVersion,
		UUID:           svc.UUID,
		Vendor:         svc.Vendor,
	}, nil
}

// Connection is an authenticated Redfish session used to enumerate Systems.
type Connection struct {
	api   *gofish.APIClient
	notes []string
}

// Connect authenticates against the endpoint. It prefers a Redfish session
// (docs/02 §6 — "sessions preferred over basic auth") and transparently
// falls back to HTTP basic auth when the BMC rejects session creation
// (sushy-tools and some real BMCs do); the fallback is recorded as a note so
// the quirk surfaces in scan output.
func Connect(ctx context.Context, cfg ConnectConfig) (*Connection, error) {
	base := gofish.ClientConfig{
		Endpoint:   cfg.Endpoint,
		Username:   cfg.Username,
		Password:   cfg.Password,
		Insecure:   cfg.Insecure,
		HTTPClient: httpClient(cfg.Insecure, cfg.Timeout),
	}

	api, sessErr := gofish.ConnectContext(ctx, base)
	if sessErr == nil {
		return &Connection{api: api}, nil
	}

	// The session attempt is spent; retry with a fresh client in basic-auth
	// mode (no SessionService POST).
	base.BasicAuth = true
	base.HTTPClient = httpClient(cfg.Insecure, cfg.Timeout)
	api, basicErr := gofish.ConnectContext(ctx, base)
	if basicErr != nil {
		return nil, fmt.Errorf("session auth failed (%v); basic auth failed: %w", sessErr, basicErr)
	}
	return &Connection{
		api:   api,
		notes: []string{fmt.Sprintf("redfish session auth rejected, using HTTP basic auth (session error: %v)", sessErr)},
	}, nil
}

// Close releases the underlying session (if any).
func (c *Connection) Close() {
	if c.api != nil {
		c.api.Logout()
	}
}

// EnumerateSystems walks every ComputerSystem behind the endpoint, enriching
// each with its managing-BMC firmware version and, where the system record
// omits them, chassis-level model/serial. Returns systems, endpoint-level
// notes (quirks encountered), and an error only if the Systems collection
// itself could not be read.
func (c *Connection) EnumerateSystems(ctx context.Context) ([]System, []string, error) {
	notes := append([]string(nil), c.notes...)
	svc := c.api.Service

	systems, err := svc.Systems()
	if err != nil {
		return nil, notes, fmt.Errorf("list systems: %w", err)
	}

	// gofish (v0.20.0) exposes no ComputerSystem.Chassis() accessor, so we
	// can only attribute chassis model/serial when the endpoint presents a
	// single chassis (holds for one-system BMCs and the sushy lab). Recorded
	// as a gofish friction point rather than guessing across many chassis.
	var soleChassis *redfish.Chassis
	if chassis, cerr := svc.Chassis(); cerr != nil {
		notes = append(notes, fmt.Sprintf("chassis walk failed: %v", cerr))
	} else if len(chassis) == 1 {
		soleChassis = chassis[0]
	}

	out := make([]System, 0, len(systems))
	for _, s := range systems {
		sys := System{
			ID:         s.ID,
			UUID:       s.UUID,
			Vendor:     s.Manufacturer,
			Model:      s.Model,
			Serial:     s.SerialNumber,
			PowerState: string(s.PowerState),
			Health:     string(s.Status.Health),
		}
		if soleChassis != nil {
			if sys.Model == "" {
				sys.Model = soleChassis.Model
			}
			if sys.Serial == "" {
				sys.Serial = soleChassis.SerialNumber
			}
			if sys.Vendor == "" {
				sys.Vendor = soleChassis.Manufacturer
			}
		}
		if mgrs, merr := s.ManagedBy(); merr != nil {
			notes = append(notes, fmt.Sprintf("system %s: manager walk failed: %v", s.ID, merr))
		} else {
			for _, m := range mgrs {
				if m.FirmwareVersion != "" {
					sys.BMCFirmware = m.FirmwareVersion
					break
				}
			}
		}
		out = append(out, sys)
	}
	return out, notes, nil
}
