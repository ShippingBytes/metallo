package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// runScans dispatches `prospectctl scans <subcommand>`.
func runScans(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fprintf(stderr, "Usage: prospectctl scans <list|get|start> [args]\n")
		return newUsageError("scans: subcommand required (list|get|start)")
	}
	switch args[0] {
	case "list":
		return runScansList(args[1:], stdout, stderr)
	case "get":
		return runScansGet(args[1:], stdout, stderr)
	case "start":
		return runScansStart(args[1:], stdout, stderr)
	default:
		return newUsageError("scans: unknown subcommand %q (want list|get|start)", args[0])
	}
}

func runScansList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scans list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit full scan records as JSON")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl scans list [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("scans list: unexpected argument %q", fs.Arg(0))
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	scans, err := newClient(*server).ListScans(ctx)
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, scans)
	}
	writeScansTable(stdout, scans)
	return nil
}

func writeScansTable(w io.Writer, scans []Scan) {
	tw := newTabwriter(w)
	fprintln(tw, "ID\tSTATUS\tTARGETS\tENDPOINTS\tSYSTEMS\tSTARTED AT\tFINISHED AT\tERROR")
	for _, s := range scans {
		finished := "-"
		if s.FinishedAt != nil {
			finished = s.FinishedAt.Format(time.RFC3339)
		}
		errCell := "-"
		if s.Error != nil {
			errCell = *s.Error
		}
		fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\t%s\t%s\n",
			shortID(s.ID), dash(s.Status), dash(strings.Join(s.Targets, ",")),
			s.FoundEndpoints, s.FoundSystems, s.StartedAt.Format(time.RFC3339), finished, errCell)
	}
	if len(scans) == 0 {
		fprintln(tw, "(no scans found)\t\t\t\t\t\t\t")
	}
	_ = tw.Flush()
	fprintf(w, "\n%d scan(s)\n", len(scans))
}

func runScansGet(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scans get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit the full scan record as JSON")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl scans get <id> [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return newUsageError("scans get: exactly one scan id argument required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	scan, err := newClient(*server).GetScan(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, scan)
	}
	writeScanDetail(stdout, scan)
	return nil
}

func writeScanDetail(w io.Writer, s Scan) {
	tw := newTabwriter(w)
	fprintf(tw, "ID:\t%s\n", s.ID)
	fprintf(tw, "Status:\t%s\n", dash(s.Status))
	fprintf(tw, "Targets:\t%s\n", dash(strings.Join(s.Targets, ", ")))
	fprintf(tw, "Found endpoints:\t%d\n", s.FoundEndpoints)
	fprintf(tw, "Found systems:\t%d\n", s.FoundSystems)
	fprintf(tw, "Started at:\t%s\n", s.StartedAt.Format(time.RFC3339))
	fprintf(tw, "Finished at:\t%s\n", timePtrStr(s.FinishedAt))
	errCell := "-"
	if s.Error != nil {
		errCell = *s.Error
	}
	fprintf(tw, "Error:\t%s\n", errCell)
	_ = tw.Flush()
}

// parseCreds splits ordered "user:pass" entries into the credential ladder
// sent to POST /api/v1/scans, matching cmd/prospectd scan's --cred parsing.
func parseCreds(raw []string) ([]Credential, error) {
	creds := make([]Credential, 0, len(raw))
	for _, c := range raw {
		user, pass, ok := strings.Cut(c, ":")
		if !ok {
			return nil, newUsageError("invalid --cred %q: want user:pass", c)
		}
		creds = append(creds, Credential{Username: user, Password: pass})
	}
	return creds, nil
}

func runScansStart(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scans start", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit scan record(s) as JSON")
	var targets stringSlice
	var creds stringSlice
	fs.Var(&targets, "targets", "target to scan: CIDR or host[:port] (repeatable)")
	fs.Var(&creds, "cred", "credential user:pass, tried in order (repeatable)")
	wait := fs.Bool("wait", false, "poll until the scan reaches a terminal status before exiting")
	pollInterval := fs.Duration("poll-interval", 2*time.Second, "--wait poll interval")
	timeout := fs.Duration("timeout", 10*time.Minute, "--wait overall timeout")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl scans start --targets CIDR|host[:port] [--cred user:pass]... [--wait]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("scans start: unexpected argument %q", fs.Arg(0))
	}
	if len(targets) == 0 {
		fs.Usage()
		return newUsageError("scans start: at least one --targets is required")
	}
	credentials, err := parseCreds(creds)
	if err != nil {
		return err
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := newClient(*server)

	startCtx, cancel := context.WithTimeout(sigCtx, requestTimeout)
	scan, err := client.StartScan(startCtx, targets, credentials)
	cancel()
	if err != nil {
		return err
	}

	if !*wait {
		if *asJSON {
			return printJSON(stdout, scan)
		}
		fprintf(stdout, "scan %s started (status=%s)\n", scan.ID, scan.Status)
		return nil
	}

	if !*asJSON {
		fprintf(stdout, "scan %s started (status=%s), waiting for completion...\n", scan.ID, scan.Status)
	}

	waitCtx, waitCancel := context.WithTimeout(sigCtx, *timeout)
	defer waitCancel()

	final, err := client.WaitForScan(waitCtx, scan.ID.String(), *pollInterval, func(s Scan) {
		if !*asJSON {
			fprintf(stdout, "scan %s: %s (endpoints=%d systems=%d)\n", shortID(s.ID), s.Status, s.FoundEndpoints, s.FoundSystems)
		}
	})
	if err != nil {
		return err
	}

	if *asJSON {
		if jsonErr := printJSON(stdout, final); jsonErr != nil {
			return jsonErr
		}
	} else {
		fprintf(stdout, "scan %s finished: %s\n", shortID(final.ID), final.Status)
		if final.Error != nil {
			fprintf(stdout, "error: %s\n", *final.Error)
		}
	}

	// The API call succeeded either way; a scan that reached "failed" is
	// still a reportable failure for a script driving `--wait`, so it maps
	// to a non-zero exit like any other run failure (exitAPIError, since
	// it isn't a usage mistake).
	if final.Status == "failed" {
		msg := "scan failed"
		if final.Error != nil {
			msg = *final.Error
		}
		return fmt.Errorf("scan %s: %s", final.ID, msg)
	}
	return nil
}
