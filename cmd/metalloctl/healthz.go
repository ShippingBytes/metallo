package main

import (
	"context"
	"flag"
	"io"
)

// runHealthz implements `metalloctl healthz`: GET /healthz, table or JSON.
func runHealthz(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("healthz", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("METALLO_SERVER", defaultServer), "metallod server URL (env METALLO_SERVER)")
	asJSON := fs.Bool("json", false, "emit the healthz response as JSON")
	fs.Usage = func() {
		fprintf(stderr, "Usage: metalloctl healthz [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("healthz: unexpected argument %q", fs.Arg(0))
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	hz, err := newClient(*server).Healthz(ctx)
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, hz)
	}

	tw := newTabwriter(stdout)
	fprintf(tw, "status:\t%s\n", hz.Status)
	fprintf(tw, "mode:\t%s\n", hz.Mode)
	fprintf(tw, "version:\t%s\n", hz.Version)
	_ = tw.Flush()
	return nil
}
