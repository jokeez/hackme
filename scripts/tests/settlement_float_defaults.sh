#!/usr/bin/env bash
# Defaults and fail-closed payer checks for settlement float scripts.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

fail() { echo "FAIL: $*" >&2; exit 1; }

grep -q 'TREASURY_ADDR:-HMC-dfc143732a1fc3bc' "$ROOT/scripts/ops/ensure_settlement_treasury_float.sh" \
  || grep -q 'LIVE_SETTLER_ADDR:-HMC-dfc143732a1fc3bc' "$ROOT/scripts/ops/ensure_settlement_treasury_float.sh" \
  || fail "ensure_settlement_treasury_float.sh must default to live settler"
grep -q 'TREASURY_ADDR:-HMC-dfc143732a1fc3bc' "$ROOT/scripts/ops/vps_settlement_autopilot.sh" \
  || fail "vps_settlement_autopilot.sh must default to live settler"
grep -q 'HMC-381c0c5e2cfcc714' "$ROOT/scripts/ops/ensure_settlement_treasury_float.sh" \
  && fail "ensure_settlement_treasury_float.sh still defaults to the legacy float" || true
grep -q 'HMC-719006d93916ad52' "$ROOT/scripts/ops/ensure_settlement_treasury_float.sh" \
  && fail "settlement float must not default to genesis treasury" || true
grep -q 'HMC-91fe007e4036c602' "$ROOT/scripts/ops/ensure_settlement_treasury_float.sh" \
  && fail "settlement float must not default to miner wallet" || true

# Genesis treasury remains the bounty payer in policy docs; settlement scripts must not adopt it.
grep -q 'HMC-719006d93916ad52' "$ROOT/docs/BUG_BOUNTY.md" || true

mock_dir="$(mktemp -d)"
cleanup() { rm -rf "$mock_dir"; }
trap cleanup EXIT

python3 - "$mock_dir" <<'PY' &
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

class H(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path.startswith("/api/status"):
            body = json.dumps({"node_address": "HMC-381c0c5e2cfcc714"}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_response(404)
        self.end_headers()
    def log_message(self, *args):
        return

httpd = HTTPServer(("127.0.0.1", 0), H)
Path(sys.argv[1], "port").write_text(str(httpd.server_address[1]))
httpd.serve_forever()
PY
mock_pid=$!
for _ in 1 2 3 4 5 6 7 8 9 10; do
  [[ -f "$mock_dir/port" ]] && break
  sleep 0.1
done
port="$(cat "$mock_dir/port")"
if CHAIN_BASE="http://127.0.0.1:${port}" TREASURY_ADDR="HMC-dfc143732a1fc3bc" \
  bash "$ROOT/scripts/ops/ensure_settlement_treasury_float.sh" >"$mock_dir/out" 2>"$mock_dir/err"; then
  kill "$mock_pid" 2>/dev/null || true
  fail "ensure_settlement_treasury_float.sh must refuse a ChainBase wallet that is not the live settler"
fi
kill "$mock_pid" 2>/dev/null || true
wait "$mock_pid" 2>/dev/null || true
grep -q 'not settlement payer\|not live settler\|is not settlement payer' "$mock_dir/err" \
  || fail "refuse message missing: $(cat "$mock_dir/err")"

echo "OK settlement float defaults"
