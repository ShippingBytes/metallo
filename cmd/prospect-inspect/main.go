// Command prospect-inspect is the in-guest ramdisk agent: a static,
// dependency-light Go binary that runs as PID 1 (/init) inside the Prospect
// ramdisk. It has two modes, selected by prospect.mode= on the kernel cmdline
// (default inspect, so every Phase 2 inspection ISO keeps working unchanged;
// the binary name predates the second mode):
//
//   - inspect: bring up the network, collect a hardware manifest
//     (docs/notes/inspection-contract.md), POST it to the server named on the
//     kernel cmdline (prospect.server=), and power the machine off.
//   - provision: stream a zstd-compressed raw OS image onto the target disk,
//     verify the decompressed SHA-256, append a cloud-init NoCloud CIDATA
//     seed partition, report progress to prospect.report=, and reboot into
//     the imaged disk (docs/notes/provisioning-contract.md). Failure reports
//     and powers off instead.
//
// Boot sequence as init (inspect):
//
//	mount /proc /sys /dev  ->  DHCP up the NICs  ->  read product_uuid  ->
//	collect facts (ghw + smart.go)  ->  POST manifest (retry ~60s)  ->
//	log everything to console  ->  power off.
//
// It also runs as an ordinary process on a dev host (PID != 1) for testing:
// it then skips mounts/networking/poweroff and just collects, printing (and
// optionally POSTing, with --server) the manifest. Build it static:
//
//	CGO_ENABLED=0 go build ./cmd/prospect-inspect
//
// LLDP note: passive LLDP capture is intentionally omitted in this spike.
// gopacket's live-capture path is awkward to make work CGO-free in a minimal
// ramdisk, and QEMU user-mode/slirp (the lab network) has no switch neighbor
// to hear, so the field would always be null here. The manifest keeps the
// nics[].lldp shape (omitted when absent) so a driver-bundled ramdisk variant
// can fill it in later without a contract change.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	fs := flag.NewFlagSet("prospect-inspect", flag.ContinueOnError)
	serverFlag := fs.String("server", "", "manifest POST target base URL (overrides env/cmdline; dev use)")
	tokenFlag := fs.String("token", "", "inspection token for X-Prospect-Token (overrides env/cmdline; dev use)")
	modeFlag := fs.String("mode", "", "agent mode: inspect|provision (overrides prospect.mode cmdline; dev use)")
	collectOnly := fs.Bool("collect-only", false, "collect and print the manifest, do not POST or power off (dev use)")
	noPower := fs.Bool("no-poweroff", false, "never power off, even when running as init (dev use)")
	// As init the kernel may hand us cmdline tokens as argv; ignore parse
	// errors so an unknown token never wedges the boot.
	_ = fs.Parse(os.Args[1:])

	isInit := os.Getpid() == 1
	start := time.Now()
	logf := consoleLogger()

	logf("prospect-inspect starting (pid=%d, init=%v)", os.Getpid(), isInit)

	// As init, guarantee a power-off no matter how we exit — returning from
	// PID 1 panics the kernel.
	if isInit && !*noPower && !*collectOnly {
		defer powerOff(logf)
	}

	if isInit {
		mountPseudoFS(logf)
		seedEntropy(logf)
		loadModules(logf)
		netCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		if iface, err := bringUpNetwork(netCtx, logf); err != nil {
			logf("network setup failed: %v (continuing; POST will likely fail)", err)
		} else {
			logf("network ready on %s", iface)
		}
		cancel()
	}

	// Mode switch (docs/notes/provisioning-contract.md): provision mode takes
	// over after the shared init/network bring-up; everything below the switch
	// is the Phase 2 inspection flow, untouched.
	if mode := resolveMode(*modeFlag, logf); mode == "provision" {
		cfg := loadProvisionConfig(resolveServer(*serverFlag, logf), resolveToken(*tokenFlag, logf))
		runProvision(cfg, isInit && !*noPower, logf)
		// Success never returns (reboot). Returning means failure (already
		// reported): as init the deferred powerOff parks the host off — the
		// contract's failure signal.
		logf("provision mode finished without reboot (failure path) in %s", time.Since(start).Round(time.Millisecond))
		return
	}

	manifest := collect(logf)
	logf("collected: %s", summaryLine(manifest))

	pretty, _ := json.MarshalIndent(manifest, "", "  ")
	logf("manifest:\n%s", pretty)

	server := resolveServer(*serverFlag, logf)
	token := resolveToken(*tokenFlag, logf)

	switch {
	case *collectOnly:
		logf("collect-only: not posting")
	case server == "":
		logf("no prospect.server configured: manifest not posted")
	default:
		if err := postManifest(server, token, manifest, logf); err != nil {
			logf("POST failed after retries: %v", err)
		} else {
			logf("manifest accepted by %s", server)
		}
	}

	logf("done in %s", time.Since(start).Round(time.Millisecond))
	// If init, the deferred powerOff runs now. Otherwise just return.
}

// consoleLogger returns a timestamped logger writing to stdout, which for PID
// 1 in the ramdisk is the kernel console (console=ttyS0 on the cmdline).
func consoleLogger() func(string, ...any) {
	return func(format string, args ...any) {
		fmt.Printf("[prospect-inspect %s] %s\n",
			time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
	}
}

// resolveServer determines the manifest POST target, in priority order:
// --server flag, PROSPECT_SERVER env, then prospect.server= on the kernel
// cmdline (the contract's fixed discovery mechanism).
func resolveServer(flagVal string, logf func(string, ...any)) string {
	if flagVal != "" {
		return strings.TrimRight(flagVal, "/")
	}
	if env := os.Getenv("PROSPECT_SERVER"); env != "" {
		return strings.TrimRight(env, "/")
	}
	if v := cmdlineValue("prospect.server"); v != "" {
		logf("server from kernel cmdline: %s", v)
		return strings.TrimRight(v, "/")
	}
	return ""
}

// resolveToken determines the inspection token to present in X-Prospect-Token,
// in priority order: --token flag, PROSPECT_TOKEN env, then prospect.token= on
// the kernel cmdline (baked into the ISO at build time, alongside
// prospect.server). Empty when the deployment runs without inspection tokens
// (e.g. --auth=disabled server).
func resolveToken(flagVal string, logf func(string, ...any)) string {
	if flagVal != "" {
		return flagVal
	}
	if env := os.Getenv("PROSPECT_TOKEN"); env != "" {
		return env
	}
	if v := cmdlineValue("prospect.token"); v != "" {
		logf("inspection token present on kernel cmdline (%d chars)", len(v))
		return v
	}
	return ""
}

// resolveMode determines the agent mode, in priority order: --mode flag,
// PROSPECT_MODE env, prospect.mode= on the kernel cmdline. Anything other
// than "provision" (including empty and unknown values) means inspect — the
// safe, Phase 2-compatible default: an unknown mode must never start writing
// disks.
func resolveMode(flagVal string, logf func(string, ...any)) string {
	mode := flagVal
	if mode == "" {
		mode = os.Getenv("PROSPECT_MODE")
	}
	if mode == "" {
		mode = cmdlineValue("prospect.mode")
	}
	if mode == "provision" {
		logf("mode: provision")
		return "provision"
	}
	if mode != "" && mode != "inspect" {
		logf("mode: unknown %q, defaulting to inspect", mode)
	}
	return "inspect"
}

// cmdlineValue extracts key=value from /proc/cmdline (space-separated tokens).
func cmdlineValue(key string) string {
	b, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return ""
	}
	for _, tok := range strings.Fields(string(b)) {
		if k, v, ok := strings.Cut(tok, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// postManifest POSTs the manifest to {server}/api/v1/inspections, retrying
// with capped exponential backoff for up to ~60s total. It treats any 2xx as
// success; a 4xx (e.g. 401 bad/expired token, 404 unknown system, 400 bad
// schema) is terminal and not retried, since retrying cannot change the
// outcome. token, when non-empty, is sent as X-Prospect-Token — the single-use
// inspection token that authorizes this POST (docs/notes/inspection-contract.md).
func postManifest(server, token string, m Manifest, logf func(string, ...any)) error {
	url := server + "/api/v1/inspections"
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}

	client := &http.Client{Timeout: 10 * time.Second}
	deadline := time.Now().Add(60 * time.Second)
	backoff := time.Second
	attempt := 0

	for {
		attempt++
		code, respBody, err := postOnce(client, url, token, body)
		switch {
		case err != nil:
			logf("POST attempt %d: %v", attempt, err)
		case code >= 200 && code < 300:
			logf("POST attempt %d: %d %s", attempt, code, strings.TrimSpace(respBody))
			return nil
		case code >= 400 && code < 500:
			return fmt.Errorf("server rejected manifest: %d %s", code, strings.TrimSpace(respBody))
		default:
			logf("POST attempt %d: server %d %s", attempt, code, strings.TrimSpace(respBody))
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("giving up after %d attempt(s)", attempt)
		}
		time.Sleep(backoff)
		if backoff < 8*time.Second {
			backoff *= 2
		}
	}
}

func postOnce(client *http.Client, url, token string, body []byte) (int, string, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Prospect-Token", token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String(), nil
}
