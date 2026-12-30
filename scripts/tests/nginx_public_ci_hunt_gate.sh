#!/usr/bin/env bash
# Public hub may expose only the customer-safe Hunt catalog, CI token routes,
# and authenticated campaign deliverable GET/HEAD, including /escrow.
# Admin Hunt create/inventory and /api/fuzz/escrow/v2 stay on the catch-all 403.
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
grep -q 'deliverable|escrow)' "$SITE" || fail "campaign deliverable allowlist must include escrow"

python3 - "$SITE" <<'PY' || fail "allowlist or catch-all check failed"
import pathlib, re, sys
text = pathlib.Path(sys.argv[1]).read_text()

def block(name):
    m = re.search(rf"location = {re.escape(name)} \{{(.*?)\n    \}}", text, re.S)
    if not m:
        raise SystemExit(f"missing block {name}")
    return m.group(1)

def regex_block(pattern):
    m = re.search(rf"location ~ {re.escape(pattern)} \{{(.*?)\n    \}}", text, re.S)
    if not m:
        raise SystemExit(f"missing regex block {pattern}")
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

# CI routes stay POST-only so a public GET is nginx 403.
for name, body in (("/api/ci/dig", dig), ("/api/ci/hunt", hunt), ("/api/ci/hunt/baseline", base)):
    if "limit_except POST { deny all; }" not in body:
        raise SystemExit(f"{name} must deny GET")
    if re.search(r"limit_except[^\n]*GET", body):
        raise SystemExit(f"{name} must not allow GET")

def timeout_sec(body, name):
    m = re.search(r"proxy_read_timeout\s+(\d+)s;", body)
    if not m:
        raise SystemExit(f"{name} missing proxy_read_timeout")
    s = re.search(r"proxy_send_timeout\s+(\d+)s;", body)
    if not s:
        raise SystemExit(f"{name} missing proxy_send_timeout")
    return int(m.group(1)), int(s.group(1))

# Clone can take 180s; replay wall is up to 5m + 30s. Orders-side proxy is 9m.
need = 180 + 5 * 60 + 30
for name, body in (("/api/ci/hunt", hunt), ("/api/ci/hunt/baseline", base)):
    read_s, send_s = timeout_sec(body, name)
    if read_s < need or send_s < need:
        raise SystemExit(f"{name} timeout {read_s}/{send_s}s < clone+replay {need}s")
    if read_s < 540 or send_s < 540:
        raise SystemExit(f"{name} timeout {read_s}/{send_s}s must cover the 9m hub CI window")

api_escrow = r"^/api/fuzz/campaigns/[^/]+/(report\.html|report\.csv|report|pulse|gate|corpus/export|coverage|deliverable|escrow)$"
pool_escrow = r"^/pool/api/fuzz/campaigns/[^/]+/(report\.html|report\.csv|report|pulse|gate|corpus/export|coverage|deliverable|escrow)$"
api_body = regex_block(api_escrow)
pool_body = regex_block(pool_escrow)
get_head_guard = "if ($request_method !~ ^(GET|HEAD)$) { return 403; }"
for name, body in (("/api/fuzz/campaigns/{id}/escrow", api_body), ("/pool/api/fuzz/campaigns/{id}/escrow", pool_body)):
    if get_head_guard not in body:
        raise SystemExit(f"{name} must allow only GET/HEAD")
    if re.search(r"limit_except[^\n]*POST", body):
        raise SystemExit(f"{name} must reject POST/write")
    if "proxy_pass http://127.0.0.1:18080;" not in body:
        raise SystemExit(f"{name} must proxy the hub node")

api_re = re.compile(api_escrow)
pool_re = re.compile(pool_escrow)
if not api_re.fullmatch("/api/fuzz/campaigns/camp-1/escrow"):
    raise SystemExit("API campaign escrow GET path must match the allowlist")
if not pool_re.fullmatch("/pool/api/fuzz/campaigns/camp-1/escrow"):
    raise SystemExit("pool API campaign escrow GET path must match the allowlist")
for closed in (
    "/api/fuzz/escrow/v2",
    "/api/fuzz/escrow/v2/open-inventory",
    "/api/fuzz/escrow/v2/legacy-inventory",
    "/api/fuzz/escrow/v2/open-drain-plan",
    "/api/fuzz/campaigns/camp-1/escrow/write",
    "/api/fuzz/campaigns",
):
    if api_re.fullmatch(closed):
        raise SystemExit(f"campaign escrow allowlist must not open {closed}")
if pool_re.fullmatch("/pool/api/fuzz/escrow/v2/open-inventory"):
    raise SystemExit("pool campaign escrow allowlist must not open v2 inventory")

# Catch-all must remain after the exact allowlist.
catch = text.rfind("location /api/ {")
if catch < 0 or "return 403;" not in text[catch:catch+80]:
    raise SystemExit("catch-all /api/ 403 missing")
for name in ("/api/hunt/packages", "/api/hunt/targets", "/api/ci/dig", "/api/ci/hunt", "/api/ci/hunt/baseline"):
    if text.find(f"location = {name}") > catch:
        raise SystemExit(f"{name} must be declared before the /api/ catch-all")

api_fuzz_deny = text.find("location ~ ^/api/fuzz(/.*)?$ {")
if api_fuzz_deny < 0 or "return 403;" not in text[api_fuzz_deny:api_fuzz_deny+80]:
    raise SystemExit("/api/fuzz catch-all 403 missing")
if text.find(f"location ~ {api_escrow}") > api_fuzz_deny:
    raise SystemExit("campaign escrow GET must be declared before the /api/fuzz 403")

pool_fuzz_deny = text.find("location ~ ^/pool/api/fuzz(/.*)?$ {")
if pool_fuzz_deny < 0 or "return 403;" not in text[pool_fuzz_deny:pool_fuzz_deny+90]:
    raise SystemExit("/pool/api/fuzz catch-all 403 missing")
if text.find(f"location ~ {pool_escrow}") > pool_fuzz_deny:
    raise SystemExit("pool campaign escrow GET must be declared before the /pool/api/fuzz 403")

# Do not open admin Hunt surfaces or escrow v2 inventory.
for banned in (
    "location = /api/hunt/campaigns",
    "location /api/hunt/",
    "location ~ ^/api/hunt",
    "location = /api/hunt/inventory",
    "location = /api/hunt/campaigns/one-shot",
    "location = /api/fuzz/escrow/v2",
    "location /api/fuzz/escrow/v2",
    "location ~ ^/api/fuzz/escrow/v2",
    "location ~ ^/pool/api/fuzz/escrow/v2",
):
    if banned in text:
        raise SystemExit(f"admin Hunt or escrow v2 surface leaked: {banned}")
print("ok")
PY

echo "[public-ci-hunt] OK"
