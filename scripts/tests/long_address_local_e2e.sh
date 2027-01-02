#!/usr/bin/env bash
# Isolated long-address E2E on a throwaway chain. No live hub, no real funds.
# Needs Linux, Go and bubblewrap; the browser half also needs Node and Chromium.
#
#   scripts/tests/long_address_local_e2e.sh
#
# Env (all optional):
#   HACKME_EXCHANGE_API_DIR  hackme-exchange-api checkout (default ../hackme-exchange-api)
#   HACKME_EXCHANGE_SPA_DIR  hackme-exchange checkout with node_modules
#                            (default ../hackme-exchange or ../hackme-exchange-demo)
#   LA_E2E_SKIP_TESTS=1      skip the existing Go/vitest long-address suites
#   LA_E2E_ONLY=orders,wallet,exchange
#   LA_E2E_PORT=28640        first of five loopback ports
#   LA_E2E_OUT=DIR           where report.json and logs are kept
#   LA_E2E_REQUIRE_ALL=1     fail when the exchange API, SPA checkout or its browser driver is missing
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GO="${GO:-go}"
PORT="${LA_E2E_PORT:-28640}"
OUT="${LA_E2E_OUT:-$(mktemp -d /tmp/hackme-long-e2e-out.XXXXXX)}"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"
WORK="$(mktemp -d /tmp/hackme-long-e2e.XXXXXX)"
chmod 700 "$WORK"

# Drop inherited operator configuration so nothing points at a real deployment.
while IFS='=' read -r k _; do
  case "$k" in HACKME_EXCHANGE_API_DIR|HACKME_EXCHANGE_SPA_DIR) ;; HACKME_*|EXCHANGE_*|VITE_*|WORKER_ID|DESKTOP_PROFILE) unset "$k" ;; esac
done < <(env)

find_dir() { for d in "$@"; do [[ -n "$d" && -d "$d" ]] && { (cd "$d" && pwd); return; }; done; return 0; }
API="$(find_dir "${HACKME_EXCHANGE_API_DIR:-$ROOT/../hackme-exchange-api}")"
SPA="$(find_dir "${HACKME_EXCHANGE_SPA_DIR:-}" "$ROOT/../hackme-exchange" "$ROOT/../hackme-exchange-demo")"
[[ -n "${HACKME_EXCHANGE_API_DIR:-}" && -z "$API" ]] && { echo "missing $HACKME_EXCHANGE_API_DIR" >&2; exit 2; }
[[ -n "${HACKME_EXCHANGE_SPA_DIR:-}" && ! -d "${HACKME_EXCHANGE_SPA_DIR}" ]] && { echo "missing $HACKME_EXCHANGE_SPA_DIR" >&2; exit 2; }
if [[ -n "$SPA" && ! -d "$SPA/node_modules" ]]; then echo "$SPA has no node_modules (npm ci)" >&2; SPA=""; fi
if [[ "${LA_E2E_REQUIRE_ALL:-0}" == 1 && ( -z "$API" || -z "$SPA" ) ]]; then echo "exchange API and SPA checkouts required" >&2; exit 2; fi
if [[ "${LA_E2E_REQUIRE_ALL:-0}" == 1 && ! -f "$SPA/scripts/long_address_local_e2e.mjs" ]]; then echo "$SPA has no scripts/long_address_local_e2e.mjs" >&2; rm -rf "${WORK:?}"; exit 2; fi

cleanup() {
  cp "$WORK"/run/*.log "$WORK"/run/*.png "$OUT"/ 2>/dev/null || true
  rm -rf "${WORK:?}"
}
trap cleanup EXIT
mkdir -p "$WORK/bin" "$WORK/run" "$WORK/repo"

# Private network and PID namespaces keep the run away from live services.
ISO=(bwrap --dev-bind / / --unshare-net --unshare-pid --proc /proc --die-with-parent)
if ! command -v bwrap >/dev/null || ! "${ISO[@]}" true 2>/dev/null; then
  echo "bubblewrap with unprivileged network/PID namespaces is required" >&2
  exit 2
fi
echo "[long-e2e] running in private network and PID namespaces"

echo "[long-e2e] building (output: $OUT)"
cd "$ROOT"
# Nodes look for operator secrets and state under their repo root, so give them
# a private copy of the tracked files only.
git ls-files -z --cached | tar --null --ignore-failed-read -T - -cf - 2>/dev/null | tar -xf - -C "$WORK/repo"
[[ -f "$WORK/repo/go.mod" ]] || { echo "could not export tracked files from $ROOT" >&2; exit 2; }
"$GO" build -o "$WORK/bin/hackme" .
"$GO" build -o "$WORK/bin/coordinator" ./cmd/coordinator
"$GO" build -tags longe2e -o "$WORK/bin/driver" ./tools/long_address_local_e2e
# The wallet bridge hard-codes the exchange URL; repoint it for this test build only.
"$GO" build -ldflags "-X main.exchangeLoginAPIBase=http://127.0.0.1:$((PORT+2)) -X main.exchangeLoginReturnURL=https://exchange.hackme.tech/" -o "$WORK/bin/hackme-wallet" .
if [[ -n "$API" ]]; then
  (cd "$API" && "$GO" build -o "$WORK/bin/exchange-api" ./cmd/exchange-api && "$GO" build -o "$WORK/bin/compat-audit" ./scripts/audit_hmc_address_compat.go)
fi

rc=0
suites=""
suite() { # name, command...
  local name="$1" st=PASS; shift
  if "$@" >"$OUT/suite-$name.log" 2>&1; then echo "PASS         suite.$name"; else echo "FAIL         suite.$name (see $OUT/suite-$name.log)"; rc=1; st=FAIL; fi
  suites="${suites:+$suites,}$name=$st"
}
if [[ "${LA_E2E_SKIP_TESTS:-0}" != 1 ]]; then
  suite node "$GO" test -count=1 -v -run 'Long|TestOrdersFundE2E|TestExchangeLogin|TestParseOptionalHMCAddressFormats|TestPresentedMinerAddress|TestPayoutAddressForMinerKeepsExactOwnedForm' . ./internal/chain ./cmd/coordinator ./cmd/minersign
  [[ -n "$API" ]] && suite exchange-api bash -c 'cd "$1" && "${@:2}"' _ "$API" "$GO" test -count=1 -v -run Long ./internal/...
  [[ -n "$SPA" ]] && suite spa bash -c 'cd "$1" && shift && "$@"' _ "$SPA" npx --no-install vitest run src/walletLogin.test.ts src/adapters/deskWallet.test.ts src/labCustody.test.ts src/deskDepositAddress.test.ts
fi

"${ISO[@]}" "$WORK/bin/driver" -bin "$WORK/bin" -work "$WORK/run" -repo "$WORK/repo" -port "$PORT" -suites "$suites" \
  -spa "$SPA" -only "${LA_E2E_ONLY:-}" -out "$OUT/report.json" 2>&1 | tee "$OUT/run.log" || rc=1
echo "[long-e2e] report: $OUT/report.json (local evidence only; this does not close the gate)"
exit "$rc"
