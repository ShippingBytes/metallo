package main

import (
	"encoding/json"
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
