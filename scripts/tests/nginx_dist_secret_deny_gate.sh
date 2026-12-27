#!/usr/bin/env bash
# Public /dist/ must refuse wallet seeds and .secrets even if they exist on disk.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SNIP="$ROOT/scripts/ops/nginx/hackme-dist-downloads.snippet.conf"
SITE="$ROOT/scripts/ops/nginx/hackme-site-domain.tls.conf"
DL="$ROOT/deploy/nginx/hackme-dl-origin.conf"
DEPLOY="$ROOT/scripts/ops/deploy_hackme_site.sh"

fail() { echo "[dist-secret-deny] FAIL: $*" >&2; exit 1; }

[[ -f "$SNIP" ]] || fail "missing $SNIP"
grep -q 'location ^~ /dist/private_' "$SNIP" || fail "snippet must 404 /dist/private_*"
grep -q 'location ^~ /dist/.secrets' "$SNIP" || fail "snippet must 404 root /dist/.secrets"
grep -q 'secrets' "$SNIP" || fail "snippet must 404 /dist/**/.secrets"
grep -q '(seed|hex)' "$SNIP" || fail "snippet must 404 /dist/**/*.seed"
grep -q 'node_ed25519' "$SNIP" || fail "snippet must name node_ed25519.seed"
grep -q 'coordinator_worker_token' "$SNIP" || fail "snippet must 404 coordinator_worker_token copies"
grep -q '\\.env' "$SNIP" || fail "snippet must 404 dotenv files at /dist/ and nested packs"
grep -q 'prepaid_hub\\.secret' "$SNIP" || fail "snippet must 404 pool.orders.prepaid_hub.secret"
grep -q 'return 404' "$SNIP" || fail "snippet deny locations must return 404"

grep -q 'include /etc/nginx/snippets/hackme-dist-downloads.conf;' "$SITE" \
  || fail "apex TLS vhost must include the dist snippet"
grep -q 'include /etc/nginx/snippets/hackme-dist-downloads.conf;' "$DL" \
  || fail "dl/origin vhost must include the dist snippet"

grep -q 'hackme-dist-downloads.snippet.conf' "$DEPLOY" \
  || fail "site deploy must install the dist snippet"
grep -q 'hackme-dist-downloads.conf' "$DEPLOY" \
  || fail "site deploy must install /etc/nginx/snippets/hackme-dist-downloads.conf"

# Deny locations must not name the published onboarding token files.
if grep -E 'location .*return 404' -A1 "$SNIP" | grep -Eq 'miner\.token|orders\.token'; then
  fail "snippet must not deny published miner/Orders token filenames"
fi
if grep -E 'location' "$SNIP" | grep -Eq 'miner\.token|orders\.token'; then
  fail "snippet must not deny published miner/Orders token filenames"
fi

echo "[dist-secret-deny] OK"
