package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// runHosts dispatches `prospectctl hosts <subcommand>`.
func runHosts(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fprintf(stderr, "Usage: prospectctl hosts <list|get|inspect> [args]\n")
		return newUsageError("hosts: subcommand required (list|get|inspect)")
	}
	switch args[0] {
	case "list":
		return runHostsList(args[1:], stdout, stderr)
	case "get":
		return runHostsGet(args[1:], stdout, stderr)
	case "inspect":
		return runHostsInspect(args[1:], stdout, stderr)
	default:
		return newUsageError("hosts: unknown subcommand %q (want list|get|inspect)", args[0])
	}
}

func runHostsList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("hosts list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit full host records as JSON")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl hosts list [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("hosts list: unexpected argument %q", fs.Arg(0))
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	hosts, err := newClient(*server).ListHosts(ctx)
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, hosts)
	}
	writeHostsTable(stdout, hosts)
	return nil
}

func writeHostsTable(w io.Writer, hosts []Host) {
	tw := newTabwriter(w)
	fprintln(tw, "ID\tENDPOINT\tSYSTEM\tVENDOR\tMODEL\tSERIAL\tPOWER\tSTATE\tARCH\tMEM GIB\tLAST SEEN")
	for _, h := range hosts {
		fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			shortID(h.ID), h.Endpoint, dash(h.SystemID), dashPtr(h.Vendor), dashPtr(h.Model),
			dashPtr(h.Serial), dashPtr(h.PowerState), dash(h.State), dashPtr(h.CPUArch),
			memGiB(h.MemoryBytes), h.LastSeen.Format(time.RFC3339))
	}
	if len(hosts) == 0 {
		fprintln(tw, "(no hosts found)\t\t\t\t\t\t\t\t\t\t")
	}
	_ = tw.Flush()
	fprintf(w, "\n%d host(s)\n", len(hosts))
}

func runHostsGet(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("hosts get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit the full host record as JSON")
	withSnapshots := fs.Bool("snapshots", false, "also list hardware snapshots for this host")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl hosts get <id> [--server URL] [--json] [--snapshots]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return newUsageError("hosts get: exactly one host id argument required")
	}
	id := fs.Arg(0)

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	client := newClient(*server)

	host, err := client.GetHost(ctx, id)
	if err != nil {
		return err
	}

	var snaps []Snapshot
	if *withSnapshots {
		snaps, err = client.ListHostSnapshots(ctx, id)
		if err != nil {
			return err
		}
	}

	if *asJSON {
		if *withSnapshots {
			return printJSON(stdout, struct {
				Host      Host       `json:"host"`
				Snapshots []Snapshot `json:"snapshots"`
			}{host, snaps})
		}
		return printJSON(stdout, host)
	}

	writeHostDetail(stdout, host)
	if *withSnapshots {
		fprintln(stdout)
		writeSnapshotsTable(stdout, snaps)
	}
	return nil
}

func writeHostDetail(w io.Writer, h Host) {
	tw := newTabwriter(w)
	fprintf(tw, "ID:\t%s\n", h.ID)
	fprintf(tw, "Endpoint:\t%s\n", h.Endpoint)
	fprintf(tw, "System ID:\t%s\n", dash(h.SystemID))
	fprintf(tw, "State:\t%s\n", dash(h.State))
	fprintf(tw, "Vendor:\t%s\n", dashPtr(h.Vendor))
	fprintf(tw, "Model:\t%s\n", dashPtr(h.Model))
	fprintf(tw, "Serial:\t%s\n", dashPtr(h.Serial))
	fprintf(tw, "Power state:\t%s\n", dashPtr(h.PowerState))
	fprintf(tw, "Health:\t%s\n", dashPtr(h.Health))
	fprintf(tw, "BMC firmware:\t%s\n", dashPtr(h.BMCFirmware))
	fprintf(tw, "Redfish version:\t%s\n", dashPtr(h.RedfishVersion))
	fprintf(tw, "CPU arch:\t%s\n", dashPtr(h.CPUArch))
	fprintf(tw, "CPU model:\t%s\n", dashPtr(h.CPUModel))
	fprintf(tw, "CPU cores:\t%s\n", intPtrStr(h.CPUCores))
	fprintf(tw, "Memory (GiB):\t%s\n", memGiB(h.MemoryBytes))
	fprintf(tw, "Disks:\t%s\n", intPtrStr(h.DiskCount))
	fprintf(tw, "NICs:\t%s\n", intPtrStr(h.NICCount))
	fprintf(tw, "GPUs:\t%s\n", intPtrStr(h.GPUCount))
	fprintf(tw, "First seen:\t%s\n", h.FirstSeen.Format(time.RFC3339))
	fprintf(tw, "Last seen:\t%s\n", h.LastSeen.Format(time.RFC3339))
	fprintf(tw, "Inspected at:\t%s\n", timePtrStr(h.InspectedAt))
	_ = tw.Flush()
}

func writeSnapshotsTable(w io.Writer, snaps []Snapshot) {
	tw := newTabwriter(w)
	fprintln(tw, "SNAPSHOT ID\tTAKEN AT\tSCHEMA VERSION")
	for _, s := range snaps {
		fprintf(tw, "%s\t%s\t%d\n", shortID(s.ID), s.TakenAt.Format(time.RFC3339), s.SchemaVersion)
	}
	if len(snaps) == 0 {
		fprintln(tw, "(no snapshots found)\t\t")
	}
	_ = tw.Flush()
}

// memGiB renders a *int64 byte count as GiB with one decimal, "-" when nil.
func memGiB(b *int64) string {
	if b == nil {
		return "-"
	}
	return strconv.FormatFloat(float64(*b)/(1<<30), 'f', 1, 64)
}

// intPtrStr renders a *int cell, "-" when nil.
func intPtrStr(i *int) string {
	if i == nil {
		return "-"
	}
	return strconv.Itoa(*i)
}

// timePtrStr renders a *time.Time cell, "-" when nil.
func timePtrStr(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.Format(time.RFC3339)
}

// runHostsInspect implements `prospectctl hosts inspect <id>` — the one-command
// way to deep-inspect a host. It enqueues an inspect action via
// POST /api/v1/hosts/{id}/actions; the server-side action engine then mints
// the inspection token, builds the ramdisk ISO, serves it from prospectd's own
// /boot/ handler, and drives the BMC's virtual-media boot — so the operator
// never runs build-iso.sh or a side-channel HTTP server (the old quickstart
// dance). With --wait it polls the action to a terminal status and prints the
// engine's step log, mapping a failed action to a non-zero exit.
func runHostsInspect(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("hosts inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit the final action record as JSON")
	wait := fs.Bool("wait", false, "poll until the action reaches a terminal status before exiting")
	pollInterval := fs.Duration("poll-interval", 2*time.Second, "--wait poll interval")
	timeout := fs.Duration("timeout", 25*time.Minute, "--wait overall timeout (an inspect boot can take minutes)")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl hosts inspect <id> [--wait] [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	// Allow the host id before the flags (e.g. `hosts inspect <id> --wait`),
	// which reads naturally but would otherwise stop Go's flag parser.
	flagArgs, positional := splitFlagsAndArgs(fs, args)
	if err := fs.Parse(flagArgs); err != nil {
		return &usageError{msg: err.Error()}
	}
	if len(positional) != 1 {
		fs.Usage()
		return newUsageError("hosts inspect: exactly one host id argument required")
	}
	hostID := positional[0]

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := newClient(*server)

	startCtx, cancel := context.WithTimeout(sigCtx, requestTimeout)
	a, err := client.CreateHostAction(startCtx, hostID, "inspect")
	cancel()
	if err != nil {
		return err
	}

	if !*wait {
		if *asJSON {
			return printJSON(stdout, a)
		}
		fprintf(stdout, "inspect action %s started (status=%s) for host %s\n", shortID(a.ID), a.Status, shortID(a.HostID))
		return nil
	}

	if !*asJSON {
		fprintf(stdout, "inspect action %s started (status=%s), waiting for completion...\n", shortID(a.ID), a.Status)
	}

	waitCtx, waitCancel := context.WithTimeout(sigCtx, *timeout)
	defer waitCancel()

	// Only print step lines we haven't shown yet as the engine appends them.
	seenSteps := len(a.Steps)
	final, err := client.WaitForAction(waitCtx, a.ID.String(), *pollInterval, func(cur Action) {
		if *asJSON {
			return
		}
		for _, s := range cur.Steps[seenSteps:] {
			fprintf(stdout, "inspect %s: %s — %s\n", shortID(cur.ID), s.Step, detailOrOK(s.Detail))
		}
		seenSteps = len(cur.Steps)
	})
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, final)
	}
	fprintf(stdout, "inspect action %s finished: %s\n", shortID(final.ID), final.Status)
	if final.Error != nil {
		fprintf(stdout, "error: %s\n", *final.Error)
	}
	if final.Status == "failed" {
		msg := "inspect failed"
		if final.Error != nil {
			msg = *final.Error
		}
		return fmt.Errorf("inspect %s: %s", final.ID, msg)
	}
	return nil
}

// detailOrOK renders an action step's detail, falling back to "ok" when the
// engine recorded a step with no detail (the step log's non-failure entries
// are often terse).
func detailOrOK(s string) string {
	if strings.TrimSpace(s) == "" {
		return "ok"
	}
	return s
}
