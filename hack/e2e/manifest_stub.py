#!/usr/bin/env python3
"""manifest_stub.py — a stand-in for the server's POST /api/v1/inspections
receiver, used by hack/e2e/inspect-e2e.sh while the real endpoint may not yet
exist (a concurrent agent owns it). It implements exactly the Phase 2 contract
response shape (docs/notes/inspection-contract.md):

    POST /api/v1/inspections  ->  202 {"snapshot_id": "<uuid>"}

and saves the raw request body to --out so the test can assert on it. Any
other path returns 404. Runs with only the Python stdlib (no deps).

Usage: manifest_stub.py --host 127.0.0.1 --port 9099 --out /path/manifest.json
"""
import argparse
import json
import sys
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


def make_handler(out_path):
    class Handler(BaseHTTPRequestHandler):
        # Quiet the default noisy logging; print concise lines to stderr.
        def log_message(self, fmt, *args):
            sys.stderr.write("[manifest-stub] " + (fmt % args) + "\n")

        def do_POST(self):
            if self.path.rstrip("/") != "/api/v1/inspections":
                self.send_error(404, "unknown path")
                return
            # Phase 1 security: POST /api/v1/inspections requires an inspection
            # token. The real server validates it (single-use, hashed); this
            # stub only checks the header is present — enough to prove the
            # ramdisk agent baked prospect.token= in and sent X-Prospect-Token.
            token = self.headers.get("X-Prospect-Token", "")
            if not token:
                sys.stderr.write("[manifest-stub] rejected: no X-Prospect-Token\n")
                self.send_error(401, "inspection token required")
                return
            sys.stderr.write("[manifest-stub] X-Prospect-Token present (%d chars)\n" % len(token))
            length = int(self.headers.get("Content-Length", 0))
            body = self.rfile.read(length) if length else b""
            try:
                parsed = json.loads(body)
            except Exception as e:  # noqa: BLE001
                self.send_error(400, f"bad json: {e}")
                return
            with open(out_path, "wb") as f:
                f.write(body)
            sys.stderr.write(
                "[manifest-stub] captured manifest: system_uuid=%s bytes=%d\n"
                % (parsed.get("system_uuid", "?"), len(body))
            )
            resp = json.dumps({"snapshot_id": str(uuid.uuid4())}).encode()
            self.send_response(202)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(resp)))
            self.end_headers()
            self.wfile.write(resp)

    return Handler


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--host", default="0.0.0.0")
    ap.add_argument("--port", type=int, required=True)
    ap.add_argument("--out", required=True)
    args = ap.parse_args()
    srv = ThreadingHTTPServer((args.host, args.port), make_handler(args.out))
    sys.stderr.write(f"[manifest-stub] listening on {args.host}:{args.port}, out={args.out}\n")
    srv.serve_forever()


if __name__ == "__main__":
    main()
