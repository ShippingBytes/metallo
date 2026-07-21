package main

import (
	"context"
	"flag"
	"io"
	"time"
)

// runRules dispatches `prospectctl rules <subcommand>`.
func runRules(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fprintf(stderr, "Usage: prospectctl rules <list|create|dry-run> [args]\n")
		return newUsageError("rules: subcommand required (list|create|dry-run)")
	}
	switch args[0] {
	case "list":
		return runRulesList(args[1:], stdout, stderr)
	case "create":
		return runRulesCreate(args[1:], stdout, stderr)
	case "dry-run":
		return runRulesDryRun(args[1:], stdout, stderr)
	default:
		return newUsageError("rules: unknown subcommand %q (want list|create|dry-run)", args[0])
	}
}

func runRulesList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("rules list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit full rule records as JSON")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl rules list [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("rules list: unexpected argument %q", fs.Arg(0))
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	rules, err := newClient(*server).ListRules(ctx)
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, rules)
	}
	writeRulesTable(stdout, rules)
	return nil
}

func writeRulesTable(w io.Writer, rules []Rule) {
	tw := newTabwriter(w)
	fprintln(tw, "ID\tNAME\tPRIORITY\tSELECTOR\tPROFILE ID\tUPDATED")
	for _, r := range rules {
		fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n",
			shortID(r.ID), r.Name, r.Priority, r.Selector,
			shortID(r.ProfileID), r.UpdatedAt.Format(time.RFC3339))
	}
	if len(rules) == 0 {
		fprintln(tw, "(no rules found)\t\t\t\t\t")
	}
	_ = tw.Flush()
	fprintf(w, "\n%d rule(s)\n", len(rules))
}

func runRulesCreate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("rules create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit the created rule as JSON")
	name := fs.String("name", "", "rule name (required)")
	priority := fs.Int("priority", 0, "integer priority (higher wins)")
	selector := fs.String("selector", "", "CEL selector over facts+labels (required)")
	profileID := fs.String("profile-id", "", "target profile UUID (required)")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl rules create --name NAME --selector CEL --profile-id UUID [--priority N] [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("rules create: unexpected argument %q", fs.Arg(0))
	}
	if *name == "" || *selector == "" || *profileID == "" {
		fs.Usage()
		return newUsageError("rules create: --name, --selector, and --profile-id are required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	rule, err := newClient(*server).CreateRule(ctx, createRuleRequest{
		Name:      *name,
		Priority:  *priority,
		Selector:  *selector,
		ProfileID: *profileID,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, rule)
	}
	fprintf(stdout, "rule %s created (id=%s)\n", rule.Name, rule.ID)
	return nil
}

// runRulesDryRun evaluates the stored rule set over the whole fleet without
// writing anything — POST /api/v1/rules/dry-run.
func runRulesDryRun(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("rules dry-run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit the full dry-run result as JSON")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl rules dry-run [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("rules dry-run: unexpected argument %q", fs.Arg(0))
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	res, err := newClient(*server).DryRunRules(ctx)
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, res)
	}
	writeDryRunResult(stdout, res)
	return nil
}

// writeDryRunResult renders a DryRunResult as a compact human-readable diff:
// the counts summary, one table per non-empty bucket, and the skipped count.
func writeDryRunResult(w io.Writer, res DryRunResult) {
	tw := newTabwriter(w)
	fprintf(tw, "BUCKET\tCOUNT\n")
	for _, k := range []string{"assign", "change", "clear", "ambiguous"} {
		fprintf(tw, "%s\t%d\n", k, res.Counts[k])
	}
	fprintf(tw, "skipped (no facts)\t%d\n", res.Skipped)
	_ = tw.Flush()

	writeDryRunBucket(w, "WOULD ASSIGN", res.WouldAssign)
	writeDryRunBucket(w, "WOULD CHANGE", res.WouldChange)
	writeDryRunBucket(w, "WOULD CLEAR", res.WouldClear)
	writeDryRunBucket(w, "AMBIGUOUS", res.Ambiguous)
}

// writeDryRunBucket prints one dry-run bucket as a table, prefixed by title.
// It is a no-op when the bucket is empty.
func writeDryRunBucket(w io.Writer, title string, rows []DryRunHost) {
	if len(rows) == 0 {
		return
	}
	fprintf(w, "\n%s (%d)\n", title, len(rows))
	tw := newTabwriter(w)
	fprintln(tw, "HOST ID\tCURRENT PROFILE\tNEW PROFILE\tRULE")
	for _, r := range rows {
		fprintf(tw, "%s\t%s\t%s\t%s\n",
			shortHostID(r.HostID), dash(r.CurrentProfile), dash(r.NewProfile), dash(r.Rule))
	}
	_ = tw.Flush()
}

// shortHostID returns the first 8 hex chars of a UUID-shaped string for
// compact table display; when the input isn't UUID-shaped it's returned as-is.
func shortHostID(s string) string {
	if len(s) >= 8 && s[8] == '-' {
		return s[:8]
	}
	return s
}
