// Command prospectctl is the operator CLI for prospectd's REST API
// (internal/api/router.go). It is a plain HTTP client — see client.go and
// types.go — with no dependency on internal/api or internal/store, so it
// builds and runs standalone against any prospectd instance reachable over
// HTTP.
//
// Global configuration, honored by every subcommand:
//
//	--server URL       prospectd base URL (env PROSPECT_SERVER, default
//	                    http://127.0.0.1:8420)
//	env PROSPECT_TOKEN  sent as "Authorization: Bearer <token>" on every
//	                    request when set; never accepted as a flag (so it
//	                    can't land in shell history or a process listing),
//	                    never logged, never echoed back.
//
// Subcommands:
//
//	hosts list [--json]
//	hosts get <id> [--json] [--snapshots]
//	scans list [--json]
//	scans get <id> [--json]
//	scans start --targets ... [--cred user:pass]... [--json] [--wait]
//	profiles list [--json]
//	profiles create --name --image-url --image-sha256 [--seed-user-data TMPL | --seed-user-data-file PATH] [--description] [--json]
//	rules list [--json]
//	rules create --name --selector --profile-id [--priority N] [--json]
//	rules dry-run [--json]
//	actions list [--host ID] [--limit N] [--json]
//	actions get <id> [--json]
//	version [--json]
//	healthz [--json]
//
// Every subcommand defaults to an aligned table on stdout; --json emits
// the full JSON record(s) instead. Exit codes: 0 success, 1 API/transport
// error (including a scan that finishes in status "failed" under --wait),
// 2 usage error (bad flags/arguments, including -h/--help). Errors go to
// stderr; credentials are never printed.
package main
