package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/shippingbytes/metallo/internal/bmc"
)

// runInspect implements `metallod inspect` — the CLI trigger for an in-band
// inspection (docs/02-architecture.md §3 Stage 2). It drives one host's BMC:
// insert the ramdisk ISO as virtual media, set a one-shot CD boot override,
// and power the host on (power-cycle if already running). With --wait it then
// polls power state until the guest powers itself off, which the ramdisk agent
// does after POSTing its manifest — so a clean self-power-off is the signal
// that inspection completed.
//
// This is the CLI-only trigger for this round; the server-driven API action
// (reconciler creates it) comes later. Discovery of the target uses the
// Redfish System Id or SMBIOS UUID passed via --system.
func runInspect(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)

	endpoint := fs.String("endpoint", "127.0.0.1:8000", "BMC endpoint host[:port] (Redfish)")
	scheme := fs.String("scheme", "http", "BMC URL scheme: http|https (real BMCs use https)")
	cred := fs.String("cred", "admin:metallo0", "BMC credential user:pass")
	system := fs.String("system", "", "target System Redfish Id or SMBIOS UUID (required)")
	isoURL := fs.String("iso-url", "", "ramdisk ISO URL the BMC will fetch (required)")
	token := fs.String("token", "", "inspection token baked into the ISO (for the operator's record; the ramdisk reads it from its own cmdline and sends X-Metallo-Token)")
	insecure := fs.Bool("insecure", false, "skip TLS verification (BMCs ship self-signed certs)")
	wait := fs.Bool("wait", false, "poll power state until the guest powers itself off")
	timeout := fs.Duration("timeout", 10*time.Minute, "overall --wait timeout")
	connTimeout := fs.Duration("connect-timeout", 30*time.Second, "per-Redfish-call timeout")

	fs.Usage = func() {
		fprintf(stderr, "Usage: metallod inspect --system <id|uuid> --iso-url <url> [--endpoint host:port] [--cred user:pass] [--wait]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *system == "" {
		fs.Usage()
		return errors.New("--system is required")
	}
	if *isoURL == "" {
		fs.Usage()
		return errors.New("--iso-url is required")
	}
	user, pass, ok := strings.Cut(*cred, ":")
	if !ok {
		return fmt.Errorf("invalid --cred %q: want user:pass", *cred)
	}
	if *scheme != "http" && *scheme != "https" {
		return fmt.Errorf("invalid --scheme %q: want http or https", *scheme)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	endpointURL := fmt.Sprintf("%s://%s", *scheme, *endpoint)
	conn, err := bmc.Connect(ctx, bmc.ConnectConfig{
		Endpoint: endpointURL,
		Username: user,
		Password: pass,
		Insecure: *insecure || *scheme == "https",
		Timeout:  *connTimeout,
	})
	if err != nil {
		return fmt.Errorf("connect to BMC %s: %w", endpointURL, err)
	}
	defer conn.Close()

	fprintf(stdout, "inspect: target system %s via %s\n", *system, endpointURL)
	if *token != "" {
		fprintf(stdout, "inspect: ISO carries an inspection token (%d chars) for POST /api/v1/inspections\n", len(*token))
	}

	// 1. Insert the ramdisk ISO as virtual media.
	if err := conn.InsertVirtualMedia(ctx, *system, *isoURL); err != nil {
		return fmt.Errorf("insert virtual media: %w", err)
	}
	fprintf(stdout, "inspect: virtual media inserted (%s)\n", *isoURL)

	// 2. One-shot CD boot override so the next boot lands in the ramdisk and
	//    subsequent boots return to normal.
	if err := conn.SetBootOverride(ctx, *system, bmc.BootCD, true); err != nil {
		return fmt.Errorf("set boot override: %w", err)
	}
	fprintf(stdout, "inspect: boot override set to cd (once)\n")

	// 3. Power on, or power-cycle if the host is already running.
	state, err := conn.PowerState(ctx, *system)
	if err != nil {
		return fmt.Errorf("read power state: %w", err)
	}
	if strings.EqualFold(state, "On") {
		fprintf(stdout, "inspect: host is On, power-cycling\n")
		if err := conn.PowerCycle(ctx, *system); err != nil {
			return fmt.Errorf("power cycle: %w", err)
		}
	} else {
		fprintf(stdout, "inspect: host is %s, powering on\n", state)
		if err := conn.PowerOn(ctx, *system); err != nil {
			return fmt.Errorf("power on: %w", err)
		}
	}
	fprintf(stdout, "inspect: powered on; ramdisk booting\n")

	if !*wait {
		fprintf(stdout, "inspect: not waiting (--wait to poll for completion)\n")
		return nil
	}

	// 4. Wait for the guest to power itself off — the ramdisk's completion
	//    signal. We must first see it come On (boot), then Off, so we don't
	//    mistake the brief pre-boot Off for completion.
	return waitForInspection(ctx, conn, *system, *timeout, stdout)
}

// waitForInspection polls power state until the host powers itself off after
// having been observed On, or the timeout elapses.
func waitForInspection(ctx context.Context, conn *bmc.Connection, system string, timeout time.Duration, stdout io.Writer) error {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	sawOn := false
	for {
		state, err := conn.PowerState(ctx, system)
		if err != nil {
			fprintf(stdout, "inspect: power poll error: %v\n", err)
		} else {
			switch {
			case strings.EqualFold(state, "On"):
				if !sawOn {
					fprintf(stdout, "inspect: host is On (inspecting)\n")
				}
				sawOn = true
			case strings.EqualFold(state, "Off") && sawOn:
				fprintf(stdout, "inspect: host powered off — inspection complete\n")
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for inspection to complete (last state %q, sawOn=%v)", timeout, state, sawOn)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
