#!/usr/bin/env python3
"""provision_stub.py — the e2e stand-in for the Phase 3 server side of the
provisioning contract (docs/notes/provisioning-contract.md), used by
hack/e2e/provision-e2e.sh while the real reconciler/action engine is a later
wave. One HTTP server plays four roles:

    GET  /image.raw.zst      serve the zstd-compressed raw OS image (--image)
    GET  /seed.tar           serve the NoCloud seed tar (--seed)
    POST /provision-status   record each status report as one JSON line
                             (--status-log); requires X-Prospect-Token, 401
                             otherwise (same policy as manifest_stub.py)
    GET  /marker?...         record the query string (--marker-log): the
                             provisioned OS's cloud-init runcmd phones home
                             here — the proof that first-boot config ran.

Runs with only the Python stdlib. Usage:
    provision_stub.py --host 127.0.0.1 --port 9099 \
        --image img.raw.zst --seed seed.tar \
        --status-log status.jsonl --marker-log marker.log
"""
import argparse
import json
import os
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


def make_handler(image_path, seed_path, status_log, marker_log):
    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, fmt, *args):
            sys.stderr.write("[provision-stub] " + (fmt % args) + "\n")

        def _serve_file(self, path, ctype):
            try:
                size = os.path.getsize(path)
            except OSError:
                self.send_error(404, "file not staged")
                return
            self.send_response(200)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(size))
            self.end_headers()
            with open(path, "rb") as f:
                while True:
                    chunk = f.read(1 << 20)
                    if not chunk:
                        break
                    self.wfile.write(chunk)

        def do_GET(self):
            path = self.path.split("?", 1)[0]
            if path == "/image.raw.zst":
                self._serve_file(image_path, "application/zstd")
            elif path == "/seed.tar":
                self._serve_file(seed_path, "application/x-tar")
            elif path == "/marker":
                query = self.path.split("?", 1)[1] if "?" in self.path else ""
                with open(marker_log, "a") as f:
                    f.write(query + "\n")
                sys.stderr.write("[provision-stub] MARKER hit: %s\n" % query)
                body = b"ok"
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
            else:
                self.send_error(404, "unknown path")

        def do_POST(self):
            if self.path.rstrip("/") != "/provision-status":
                self.send_error(404, "unknown path")
                return
            token = self.headers.get("X-Prospect-Token", "")
            if not token:
                sys.stderr.write("[provision-stub] rejected status: no X-Prospect-Token\n")
                self.send_error(401, "token required")
                return
            length = int(self.headers.get("Content-Length", 0))
            body = self.rfile.read(length) if length else b""
            try:
                rep = json.loads(body)
            except Exception as e:  # noqa: BLE001
                self.send_error(400, f"bad json: {e}")
                return
            with open(status_log, "a") as f:
                f.write(body.decode() + "\n")
            sys.stderr.write(
                "[provision-stub] status: phase=%s step=%s disk=%s err=%s\n"
                % (rep.get("phase"), rep.get("step", ""), rep.get("target_disk", ""), rep.get("error", ""))
            )
            resp = b'{"ok": true}'
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(resp)))
            self.end_headers()
            self.wfile.write(resp)

    return Handler


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--host", default="0.0.0.0")
    ap.add_argument("--port", type=int, required=True)
    ap.add_argument("--image", required=True)
    ap.add_argument("--seed", required=True)
    ap.add_argument("--status-log", required=True)
    ap.add_argument("--marker-log", required=True)
    args = ap.parse_args()
    for p in (args.status_log, args.marker_log):
        open(p, "w").close()  # truncate: each run starts clean
    srv = ThreadingHTTPServer(
        (args.host, args.port),
        make_handler(args.image, args.seed, args.status_log, args.marker_log),
    )
    sys.stderr.write(f"[provision-stub] listening on {args.host}:{args.port}\n")
    srv.serve_forever()


if __name__ == "__main__":
    main()
