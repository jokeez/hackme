#!/usr/bin/env bash
# Public hub may expose only the customer-safe Hunt catalog and CI token routes.
# Admin Hunt create/inventory must stay on the catch-all 403.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SITE="$ROOT/scripts/ops/nginx/hackme-site-domain.tls.conf"

fail() { echo "[public-ci-hunt] FAIL: $*" >&2; exit 1; }

[[ -f "$SITE" ]] || fail "missing $SITE"

grep -q 'location = /api/hunt/packages' "$SITE" || fail "GET /api/hunt/packages must be allowlisted"
grep -q 'location = /api/hunt/targets' "$SITE" || fail "GET /api/hunt/targets must be allowlisted"
grep -q 'location = /api/ci/dig' "$SITE" || fail "POST /api/ci/dig must be allowlisted"
grep -q 'location = /api/ci/hunt' "$SITE" || fail "POST /api/ci/hunt must be allowlisted"
grep -q 'location = /api/ci/hunt/baseline' "$SITE" || fail "POST /api/ci/hunt/baseline must be allowlisted"

python3 - "$SITE" <<'PY' || fail "allowlist or catch-all check failed"
import pathlib, re, sys
text = pathlib.Path(sys.argv[1]).read_text()

def block(name):
    m = re.search(rf"location = {re.escape(name)} \{{(.*?)\n    \}}", text, re.S)
    if not m:
        raise SystemExit(f"missing block {name}")
    return m.group(1)

pkg = block("/api/hunt/packages")
tgt = block("/api/hunt/targets")
dig = block("/api/ci/dig")
hunt = block("/api/ci/hunt")
base = block("/api/ci/hunt/baseline")
for body, meth in ((pkg, "GET HEAD"), (tgt, "GET HEAD"), (dig, "POST"), (hunt, "POST"), (base, "POST")):
    if f"limit_except {meth}" not in body:
        raise SystemExit(f"method guard missing for {meth}")
    if "proxy_pass http://127.0.0.1:18080;" not in body:
        raise SystemExit("allowlisted route must proxy the hub node")

# Catch-all must remain after the exact allowlist.
catch = text.rfind("location /api/ {")
if catch < 0 or "return 403;" not in text[catch:catch+80]:
    raise SystemExit("catch-all /api/ 403 missing")
for name in ("/api/hunt/packages", "/api/hunt/targets", "/api/ci/dig", "/api/ci/hunt", "/api/ci/hunt/baseline"):
    if text.find(f"location = {name}") > catch:
        raise SystemExit(f"{name} must be declared before the /api/ catch-all")

# Do not open admin Hunt surfaces.
for banned in (
    "location = /api/hunt/campaigns",
    "location /api/hunt/",
    "location ~ ^/api/hunt",
    "location = /api/hunt/inventory",
    "location = /api/hunt/campaigns/one-shot",
):
    if banned in text:
        raise SystemExit(f"admin Hunt surface leaked: {banned}")
print("ok")
PY

echo "[public-ci-hunt] OK"
