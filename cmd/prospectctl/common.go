package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
)

// Exit codes (see package doc.go): 0 ok, 1 API/transport error, 2 usage.
const (
	exitOK       = 0
	exitAPIError = 1
	exitUsageErr = 2
)

// usageError marks a flag/argument-validation failure so run() can map it
// to exitUsageErr instead of exitAPIError.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func newUsageError(format string, a ...any) error {
	return &usageError{msg: fmt.Sprintf(format, a...)}
}

// exitCodeFor maps a command error to the process exit code: nil -> 0,
// *usageError -> 2, everything else (transport failures, *APIError,
// encode/decode errors) -> 1.
func exitCodeFor(err error) int {
	if err == nil {
		return exitOK
	}
	if _, ok := err.(*usageError); ok {
		return exitUsageErr
	}
	return exitAPIError
}

// envOr returns the value of environment variable key, or def if unset or
// empty.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// stringSlice collects a repeatable string flag in order, matching
// cmd/prospectd's --targets/--cred flag style.
type stringSlice []string

func (s *stringSlice) String() string { return strings.Join(*s, ",") }
func (s *stringSlice) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// fprintf/fprintln wrap fmt so terminal writes (never acted on if they
// fail) stay errcheck-clean at every call site, matching cmd/prospectd.
func fprintf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
func fprintln(w io.Writer, a ...any)               { _, _ = fmt.Fprintln(w, a...) }

// dash returns "-" for an empty/whitespace string, for compact table
// cells, matching cmd/prospectd's scan table.
func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// dashPtr renders a *string cell, "-" when nil or empty.
func dashPtr(s *string) string {
	if s == nil {
		return "-"
	}
	return dash(*s)
}

// newTabwriter returns a tabwriter configured like cmd/prospectd's table
// output (2-space padding, no minwidth).
func newTabwriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
}

// printJSON writes v as indented JSON to w.
func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// isBoolFlag reports whether f is a boolean flag (so it takes no value token).
// flag.boolValue implements the unexported boolFlag interface.
func isBoolFlag(f *flag.Flag) bool {
	bf, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && bf.IsBoolFlag()
}

// splitFlagsAndArgs separates flag tokens (with their values) from positional
// arguments so a positional may appear before flags — e.g.
// `prospectctl hosts inspect <id> --wait` — without tripping Go's flag
// package, which otherwise stops parsing at the first non-flag token and
// leaves trailing flags as extra positionals. It is flag-set-aware: a known
// non-bool flag consumes the following token as its value; `--flag=value` and
// bool flags never consume a following token. Unknown flags are passed
// through to fs.Parse, which reports them as usual.
func splitFlagsAndArgs(fs *flag.FlagSet, args []string) (flagArgs, positional []string) {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if len(tok) > 1 && tok[0] == '-' {
			name := strings.TrimLeft(tok, "-")
			hasEq := strings.IndexByte(name, '=') >= 0
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
			}
			flagArgs = append(flagArgs, tok)
			if f := fs.Lookup(name); f != nil && !isBoolFlag(f) && !hasEq && i+1 < len(args) {
				flagArgs = append(flagArgs, args[i+1])
				i++
			}
			continue
		}
		positional = append(positional, tok)
	}
	return flagArgs, positional
}
