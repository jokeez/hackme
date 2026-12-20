#!/usr/bin/env bash
# The Windows updater must verify latest.json.sig without a system openssl,
# and the shipped PowerShell must stay parseable on Windows PowerShell 5.1.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

fail() { echo "[update-verify] FAIL $*" >&2; exit 1; }

PS1="$ROOT/scripts/ops/update_hackme_miner.ps1"
python3 - "$PS1" <<'PY' || fail "updater script is not ASCII"
import sys
raw = open(sys.argv[1], "rb").read()
body = raw[3:] if raw.startswith(b"\xef\xbb\xbf") else raw
bad = [i for i, b in enumerate(body) if b > 127]
if bad:
    raise SystemExit(f"non-ascii byte at {bad[0]}")
if not raw.startswith(b"\xef\xbb\xbf"):
    raise SystemExit("missing UTF-8 BOM")
print("updater ascii+bom ok")
PY

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
go test ./cmd/hackme-update-verify
go test . -count=1 -run 'TestCarryUpdateTrust|TestVerifyUpdateSigFiles'
grep -q 'verify-update-sig' "$PS1" || fail "Windows updater cannot verify with hackme.exe"
grep -q 'carryUpdateTrust' "$ROOT/main.go" || fail "node start does not carry the update key"
grep -q 'verify-update-sig' "$ROOT/scripts/ops/update_hackme_miner.sh" || fail "Linux updater cannot verify with hackme when openssl is absent"
grep -q 'StartsWith($installRoot' "$PS1" || fail "Windows updater still stops every hackme process on the machine"
grep -q 'hackme-update-verify' "$ROOT/scripts/ops/update_hackme_miner.sh" || fail "Linux updater does not mention the verify helper"
grep -q 'install -m 0755 "${PAYLOAD}/hackme-update-verify"' "$ROOT/scripts/ops/update_hackme_miner.sh" || fail "Linux updater never installs hackme-update-verify"
grep -q 'hackme-wasm-check.exe' "$PS1" || fail "Windows zip updater leaves hackme-wasm-check.exe stale"
grep -q '/VERYSILENT' "$PS1" || fail "Windows Setup self-update is still interactive"
grep -q 'Compare-HackmeVersion' "$PS1" || fail "Windows updater has no downgrade check"
grep -q 'HACKME_POOL_COORDINATOR_URL' "$ROOT/scripts/release/windows/watchdog_pool_worker.bat" || fail "Windows watchdog ignores the configured coordinator URL"
go build -o "$TMP/hackme-update-verify" ./cmd/hackme-update-verify

# Published feed, if reachable, must verify with the committed public key.
if curl -fsSL --max-time 20 -o "$TMP/latest.json" https://dl.hackme.tech/dist/latest.json \
  && curl -fsSL --max-time 20 -o "$TMP/latest.json.sig" https://dl.hackme.tech/dist/latest.json.sig; then
  "$TMP/hackme-update-verify" \
    -pubkey "$ROOT/scripts/release/keys/hackme_update_ed25519.pub.pem" \
    -in "$TMP/latest.json" \
    -sig "$TMP/latest.json.sig"
  # Tamper must fail closed.
  printf 'x' >> "$TMP/latest.json"
  if "$TMP/hackme-update-verify" \
    -pubkey "$ROOT/scripts/release/keys/hackme_update_ed25519.pub.pem" \
    -in "$TMP/latest.json" \
    -sig "$TMP/latest.json.sig"; then
    fail "tampered latest.json verified"
  fi
  echo "[update-verify] published feed ok"
else
  echo "[update-verify] published feed unreachable; helper unit test still required"
fi

echo "[update-verify] PASS"
