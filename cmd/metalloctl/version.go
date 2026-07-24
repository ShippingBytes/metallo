package main

import (
	"context"
	"flag"
	"io"

	"github.com/shippingbytes/metallo/internal/version"
)

// clientVersion is the CLI's own build identity, reported alongside the
// server's so an operator can spot a version skew at a glance.
type clientVersion struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// runVersion implements `metalloctl version`: prints the CLI's own build
// version, then GET /version from the server (best-effort — a transport
// failure there is still reported as an API/transport error via the usual
// exit code, since an operator asking for versions almost always wants to
// know the server is unreachable).
func runVersion(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", envOr("METALLO_SERVER", defaultServer), "metallod server URL (env METALLO_SERVER)")
	asJSON := fs.Bool("json", false, "emit client+server version as JSON")
	fs.Usage = func() {
		fprintf(stderr, "Usage: metalloctl version [--server URL] [--json]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return &usageError{msg: err.Error()}
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return newUsageError("version: unexpected argument %q", fs.Arg(0))
	}

	client := clientVersion{Version: version.Version, Commit: version.Commit}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	serverVersion, err := newClient(*server).Version(ctx)

	if !*asJSON {
		// The client's own version is always printable, even if the server
		// is unreachable — print it before checking err so an operator
		// still gets that half of the answer.
		tw := newTabwriter(stdout)
		fprintf(tw, "metalloctl:\t%s (%s)\n", client.Version, client.Commit)
		if err == nil {
			fprintf(tw, "metallod:\t%s (%s, mode=%s)\n", serverVersion.Version, serverVersion.Commit, serverVersion.Mode)
		}
		_ = tw.Flush()
	}
	if err != nil {
		return err
	}

	if *asJSON {
		return printJSON(stdout, struct {
			Client clientVersion   `json:"client"`
			Server VersionResponse `json:"server"`
		}{client, serverVersion})
	}
	return nil
}
