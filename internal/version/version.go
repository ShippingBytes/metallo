package version

// These are set via -ldflags at build time, e.g.:
//
//	go build -ldflags "-X github.com/shippingbytes/metallo/internal/version.Version=v0.1.0 \
//	  -X github.com/shippingbytes/metallo/internal/version.Commit=$(git rev-parse HEAD) \
//	  -X github.com/shippingbytes/metallo/internal/version.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
//
// The Makefile's "build" target wires these from git describe/rev-parse.
var (
	// Version is the semantic version or `git describe` output.
	Version = "dev"
	// Commit is the git commit SHA the binary was built from.
	Commit = "none"
	// Date is the UTC build timestamp.
	Date = "unknown"
)

// String returns a compact, human-readable version string suitable for
// logging and CLI output, e.g. "v0.1.0 (abc1234, 2026-07-17T00:00:00Z)".
func String() string {
	return Version + " (" + Commit + ", " + Date + ")"
}
