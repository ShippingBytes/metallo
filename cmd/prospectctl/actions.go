package main

import (
	"context"
	"flag"
	"io"
	"time"
)

// runActions dispatches `prospectctl actions <subcommand>`.
func runActions(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fprintf(stderr, "Usage: prospectctl actions <list|get> [args]\n")
		return newUsageError("actions: subcommand required (list|get)")
	}
	switch args[0] {
	case "list":
		return runActionsList(args[1:], stdout, stderr)
	case "get":
		return runActionsGet(args[1:], stdout, stderr)
	default:
		return newUsageError("actions: unknown subcommand %q (want list|get)", args[0])
	}
}

func runActionsList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("actions list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit full action records as JSON")
	limit := fs.Int("limit", 100, "cap on the number of actions returned (newest first); 0 or negative leaves the server default")
	host := fs.String("host", "", "restrict to one host's actions (uses GET /api/v1/hosts/{id}/actions)")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl actions list [--host ID] [--limit N] [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("actions list: unexpected argument %q", fs.Arg(0))
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	client := newClient(*server)

	var actions []Action
	var err error
	if *host != "" {
		actions, err = client.ListHostActions(ctx, *host)
	} else {
		actions, err = client.ListActions(ctx, *limit)
	}
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, actions)
	}
	writeActionsTable(stdout, actions)
	return nil
}

func writeActionsTable(w io.Writer, actions []Action) {
	tw := newTabwriter(w)
	fprintln(tw, "ID\tHOST\tTYPE\tSTATUS\tCREATED BY\tCREATED AT\tFINISHED AT")
	for _, a := range actions {
		finished := "-"
		if a.FinishedAt != nil {
			finished = a.FinishedAt.Format(time.RFC3339)
		}
		fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			shortID(a.ID), shortID(a.HostID), a.Type, a.Status,
			dash(a.CreatedBy), a.CreatedAt.Format(time.RFC3339), finished)
	}
	if len(actions) == 0 {
		fprintln(tw, "(no actions found)\t\t\t\t\t\t")
	}
	_ = tw.Flush()
	fprintf(w, "\n%d action(s)\n", len(actions))
}

func runActionsGet(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("actions get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("PROSPECT_SERVER", defaultServer), "prospectd server URL (env PROSPECT_SERVER)")
	asJSON := fs.Bool("json", false, "emit the full action record as JSON")
	fs.Usage = func() {
		fprintf(stderr, "Usage: prospectctl actions get <id> [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return newUsageError("actions get: exactly one action id argument required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	a, err := newClient(*server).GetAction(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, a)
	}
	writeActionDetail(stdout, a)
	return nil
}

func writeActionDetail(w io.Writer, a Action) {
	tw := newTabwriter(w)
	fprintf(tw, "ID:\t%s\n", a.ID)
	fprintf(tw, "Host ID:\t%s\n", a.HostID)
	fprintf(tw, "Type:\t%s\n", a.Type)
	fprintf(tw, "Status:\t%s\n", a.Status)
	fprintf(tw, "Created by:\t%s\n", dash(a.CreatedBy))
	fprintf(tw, "Created at:\t%s\n", a.CreatedAt.Format(time.RFC3339))
	fprintf(tw, "Started at:\t%s\n", timePtrStr(a.StartedAt))
	fprintf(tw, "Finished at:\t%s\n", timePtrStr(a.FinishedAt))
	errCell := "-"
	if a.Error != nil {
		errCell = *a.Error
	}
	fprintf(tw, "Error:\t%s\n", errCell)
	_ = tw.Flush()

	if len(a.Steps) > 0 {
		fprintln(w)
		writeActionStepsTable(w, a.Steps)
	}
}

func writeActionStepsTable(w io.Writer, steps []ActionStep) {
	fprintln(w, "STEPS")
	tw := newTabwriter(w)
	fprintln(tw, "AT\tSTEP\tDETAIL")
	for _, s := range steps {
		fprintf(tw, "%s\t%s\t%s\n", s.At.Format(time.RFC3339), s.Step, dash(s.Detail))
	}
	_ = tw.Flush()
}
