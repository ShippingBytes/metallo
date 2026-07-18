package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/gianarb/prospect/internal/discovery"
)

// stringSlice collects a repeatable string flag in order.
type stringSlice []string

func (s *stringSlice) String() string { return strings.Join(*s, ",") }
func (s *stringSlice) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// runScan implements `prospectd scan` — the Phase 0 discovery spike
// (docs/03-roadmap.md Phase 0). Exits non-zero (via returned error) when no
// endpoint is found.
func runScan(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var targets stringSlice
	var creds stringSlice
	fs.Var(&targets, "targets", "target to scan: CIDR or host[:port] (repeatable)")
	fs.Var(&creds, "cred", "credential user:pass, tried in order (repeatable)")
	asJSON := fs.Bool("json", false, "emit full result structs as JSON")
	timeout := fs.Duration("timeout", discovery.DefaultTimeout, "per-probe timeout")
	concurrency := fs.Int("concurrency", 0, "max concurrent probes (0 = auto)")
	bmclibEval := fs.Bool("bmclib", false, "also run the bmclib evaluation against each endpoint")

	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectd scan --targets CIDR|host[:port] [--cred user:pass]...\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(targets) == 0 {
		fs.Usage()
		return errors.New("at least one --targets is required")
	}

	credentials, err := parseCreds(creds)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := discovery.Scan(ctx, discovery.Config{
		Targets:       targets,
		Credentials:   credentials,
		Concurrency:   *concurrency,
		Timeout:       *timeout,
		RunBMClibEval: *bmclibEval,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return err
		}
	} else {
		writeTable(stdout, res)
	}

	if len(res.Endpoints) == 0 {
		return fmt.Errorf("no endpoints found (%d target(s) tried, %d unreachable)",
			res.TargetsTried, len(res.Unreachable))
	}
	return nil
}

// parseCreds splits ordered "user:pass" entries into the credential ladder.
func parseCreds(raw []string) ([]discovery.Credential, error) {
	creds := make([]discovery.Credential, 0, len(raw))
	for _, c := range raw {
		user, pass, ok := strings.Cut(c, ":")
		if !ok {
			return nil, fmt.Errorf("invalid --cred %q: want user:pass", c)
		}
		creds = append(creds, discovery.Credential{Username: user, Password: pass})
	}
	return creds, nil
}

// fprintf/fprintln wrap fmt so terminal writes (which we never act on if they
// fail) stay errcheck-clean at every call site.
func fprintf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
func fprintln(w io.Writer, a ...any)               { _, _ = fmt.Fprintln(w, a...) }

// writeTable renders the human-readable aligned fleet table.
func writeTable(w io.Writer, res *discovery.Result) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fprintln(tw, "ENDPOINT\tSCHEME\tSYSTEM\tVENDOR\tMODEL\tSERIAL\tPOWER\tHEALTH\tBMC FW")

	rows := 0
	for _, ep := range res.Endpoints {
		if len(ep.Systems) == 0 {
			fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				ep.Addr, ep.Scheme, "(no systems)", "", "", "", "", "", "")
			rows++
			continue
		}
		for _, s := range ep.Systems {
			fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				ep.Addr, ep.Scheme, dash(s.ID), dash(s.Vendor), dash(s.Model),
				dash(s.Serial), dash(s.PowerState), dash(s.Health), dash(s.BMCFirmware))
			rows++
		}
	}
	if rows == 0 {
		fprintln(tw, "(no endpoints found)\t\t\t\t\t\t\t\t")
	}
	_ = tw.Flush()

	fprintf(w, "\n%d endpoint(s), %d system(s); %d target(s) tried, %d unreachable\n",
		len(res.Endpoints), countSystems(res), res.TargetsTried, len(res.Unreachable))

	// Surface quirks/notes and errors below the table.
	for _, ep := range res.Endpoints {
		for _, n := range ep.Notes {
			fprintf(w, "  note  [%s] %s\n", ep.Addr, n)
		}
		for _, e := range ep.Errors {
			fprintf(w, "  error [%s] %s\n", ep.Addr, e)
		}
		if ep.BMClib != nil {
			fprintf(w, "  bmclib[%s] opened=%v power=%q err=%q\n", ep.Addr, ep.BMClib.Opened, ep.BMClib.PowerState, ep.BMClib.Err)
			for _, n := range ep.BMClib.Notes {
				fprintf(w, "    bmclib-note [%s] %s\n", ep.Addr, n)
			}
		}
	}
}

func countSystems(res *discovery.Result) int {
	n := 0
	for _, ep := range res.Endpoints {
		n += len(ep.Systems)
	}
	return n
}

func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
