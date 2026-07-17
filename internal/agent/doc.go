// Package agent implements prospectd's agent mode: the component that runs
// adjacent to a management network, executes BMC calls, serves
// inspection/provisioning boot assets over HTTP, optionally provides
// ProxyDHCP/TFTP for the iPXE fallback path, and connects outbound to the
// server (mTLS, bootstrap token) — no inbound holes into the management
// network.
//
// See docs/02-architecture.md §1 (Deployment shape — "Agent mode") and §6
// (Transport: agents authenticate to server via bootstrap token → mTLS
// cert issuance).
package agent
