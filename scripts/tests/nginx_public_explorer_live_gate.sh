#!/usr/bin/env bash
# Live explorer is node HTML behind the public CSP (script-src 'self').
# The page must load /explorer.js from the node, not an inline script.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SITE="$ROOT/scripts/ops/nginx/hackme-site-domain.tls.conf"
HTML="$ROOT/explorer.html"

fail() { echo "[public-explorer-live] FAIL: $*" >&2; exit 1; }

[[ -f "$SITE" ]] || fail "missing $SITE"
[[ -f "$HTML" ]] || fail "missing $HTML"
[[ -f "$ROOT/explorer.js" ]] || fail "missing explorer.js"

grep -q 'script-src '\''self'\''' "$SITE" || fail "public CSP must keep script-src 'self'"
if grep -q "script-src 'self' 'unsafe-inline'" "$SITE"; then
  fail "public vhost must not add unsafe-inline"
fi

grep -q 'location = /pool/explorer/live' "$SITE" || fail "missing /pool/explorer/live"
grep -q 'location = /explorer.js' "$SITE" || fail "missing /explorer.js proxy"

python3 - "$SITE" <<'PY' || fail "explorer.js proxy check failed"
import pathlib, re, sys
text = pathlib.Path(sys.argv[1]).read_text()
m = re.search(r"location = /explorer\.js \{(.*?)\n    \}", text, re.S)
if not m:
    raise SystemExit("missing /explorer.js block")
body = m.group(1)
if "proxy_pass http://127.0.0.1:18080/explorer.js;" not in body:
    raise SystemExit("/explorer.js must proxy the hub node")
print("ok")
PY

if grep -q '<script>' "$HTML"; then
  fail "explorer.html still contains an inline script"
fi
grep -q '<script src="/explorer.js"></script>' "$HTML" || fail "explorer.html must load /explorer.js"

echo "[public-explorer-live] OK"
