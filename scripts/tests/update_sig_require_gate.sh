#!/usr/bin/env bash
# Prove an install can verify the signed L1 feed before HACKME_UPDATE_SIG_MODE
# defaults to require.
#
#   bash scripts/tests/update_sig_require_gate.sh
#   HACKME_LATEST_URL=file:///tmp/latest.json bash scripts/tests/update_sig_require_gate.sh
#
# This is the evidence the stable blockers list asks for. Flipping the default
# first would be the wrong order: resolve_update_pubkey only looks on local disk
# (beside the updater, or in the install dir) and never fetches the key, because
# the signature comes from the same server. Published rc20 shipped the updater
# with no key, so `require` would have made every install die on its first
# update check.
#
# Both directions are checked. A gate that only proves the happy path would pass
# just as well with verification silently disabled.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
PUBKEY="${ROOT}/scripts/release/keys/hackme_update_ed25519.pub.pem"
UPDATER="${ROOT}/scripts/ops/update_hackme_miner.sh"
FEED="${HACKME_LATEST_URL:-https://hackme.tech/dist/latest.json}"

fail() { echo "[update-sig] FAIL: $*" >&2; exit 1; }
pass() { echo "[update-sig] PASS: $*"; }

[[ -s "$PUBKEY" ]] || fail "missing $PUBKEY"
[[ -x "$UPDATER" || -f "$UPDATER" ]] || fail "missing $UPDATER"
command -v openssl >/dev/null 2>&1 || fail "openssl required"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# An install as shipped: updater with the key beside it, which is where
# resolve_update_pubkey looks first after the env override.
mkdir -p "${WORK}/install"
install -m 0755 "$UPDATER" "${WORK}/install/update_hackme_miner.sh"
install -m 0644 "$PUBKEY" "${WORK}/install/hackme_update_ed25519.pub.pem"

echo "[update-sig] feed: $FEED"
out="${WORK}/with-key.log"
if ! HACKME_LATEST_URL="$FEED" HACKME_UPDATE_SIG_MODE=require \
     bash "${WORK}/install/update_hackme_miner.sh" --install-dir "${WORK}/install" --dry-run \
     >"$out" 2>&1; then
  sed -n '1,40p' "$out" >&2
  fail "require mode could not verify the published feed from a shipped install"
fi
grep -q "ed25519 latest.json.sig ok" "$out" || {
  sed -n '1,40p' "$out" >&2
  fail "no signature verification line — require mode may be skipping the check"
}
pass "a shipped install verifies the published feed under require"

# The negative: without the key, require must refuse rather than continue.
mkdir -p "${WORK}/nokey"
install -m 0755 "$UPDATER" "${WORK}/nokey/update_hackme_miner.sh"
out2="${WORK}/no-key.log"
if HACKME_LATEST_URL="$FEED" HACKME_UPDATE_SIG_MODE=require HACKME_UPDATE_PUBKEY="" \
   bash "${WORK}/nokey/update_hackme_miner.sh" --install-dir "${WORK}/nokey" --dry-run \
   >"$out2" 2>&1; then
  # resolve_update_pubkey also falls back to the repo tree, so an in-tree run can
  # legitimately find the key; only an install that genuinely has none must die.
  if grep -q "ed25519 latest.json.sig ok" "$out2"; then
    echo "[update-sig] note: key resolved from the repo tree, negative case not exercised here"
  else
    fail "require mode continued without a verification key"
  fi
else
  grep -qE "pubkey missing|sig verify failed|latest.json.sig missing" "$out2" || {
    sed -n '1,40p' "$out2" >&2
    fail "require mode failed for some reason other than the missing key"
  }
  pass "require mode refuses an install with no verification key"
fi

echo "[update-sig] gate OK"
