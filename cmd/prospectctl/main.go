package main

import (
	"io"
	"net/http"
	"os"
	"time"
)

// requestTimeout bounds every single non-polling API call (everything but
// the per-poll GetScan calls inside `scans start --wait`, which are each
// bounded the same way but run in a loop under their own --timeout).
const requestTimeout = 15 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches to the requested subcommand and returns the process exit
// code (see doc.go). It never calls os.Exit itself so it can be unit
// tested directly.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printTopUsage(stderr)
		return exitUsageErr
	}

	var err error
	switch args[0] {
	case "hosts":
		err = runHosts(args[1:], stdout, stderr)
	case "scans":
		err = runScans(args[1:], stdout, stderr)
	case "profiles":
		err = runProfiles(args[1:], stdout, stderr)
	case "rules":
		err = runRules(args[1:], stdout, stderr)
	case "actions":
		err = runActions(args[1:], stdout, stderr)
	case "version":
		err = runVersion(args[1:], stdout, stderr)
	case "healthz":
		err = runHealthz(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		printTopUsage(stdout)
		return exitOK
	default:
		printTopUsage(stderr)
		err = newUsageError("unknown command %q", args[0])
	}

	if err != nil {
		fprintf(stderr, "prospectctl: %v\n", err)
	}
	return exitCodeFor(err)
}

func printTopUsage(w io.Writer) {
	fprintln(w, `Usage: prospectctl <command> [args]

Commands:
  hosts list                  list hosts
  hosts get <id>               show one host (add --snapshots for its snapshot history)
  hosts inspect <id>           enqueue a deep-inspect action (engine builds+serves the ISO); --wait polls to completion
  scans list                   list discovery scans
  scans get <id>                show one scan
  scans start --targets ...    start a discovery scan
  profiles list                list host profiles
  profiles create              create a host profile (--name, --image-url, --image-sha256, ...)
  rules list                   list placement rules
  rules create                 create a placement rule (--name, --selector, --profile-id, ...)
  rules dry-run                evaluate the stored rules over the fleet (no writes)
  actions list                 list actions (add --host ID to filter to one host)
  actions get <id>             show one action (with its step log)
  version                      show client and server version
  healthz                      check server liveness

Global flags (every subcommand): --server URL (env PROSPECT_SERVER, default `+defaultServer+`), --json.
Auth: set env PROSPECT_TOKEN to send it as a bearer token.`)
}

// newClient builds a Client for --server, reading the bearer token from
// PROSPECT_TOKEN (never a flag, so it can't land in shell history).
func newClient(server string) *Client {
	return NewClient(server, os.Getenv("PROSPECT_TOKEN"), &http.Client{Timeout: requestTimeout + 5*time.Second})
}
