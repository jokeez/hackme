#!/usr/bin/env bash
# Self-test L1 updater + latest.json schema against local dist (no network required).
#   bash scripts/tests/update_channel_gate.sh
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
VERSION="${VERSION:-$(tr -d ' \n\r' <"$ROOT/scripts/release/CURRENT_VERSION")}"
DIST="${DIST_DIR:-$ROOT/dist/release_${VERSION}}"
[[ -d "$DIST" ]] || { echo "[gate] missing $DIST — build or point DIST_DIR" >&2; exit 2; }
[[ -f "$DIST/hackme_${VERSION}_linux.tar.gz" ]] || { echo "[gate] missing linux tar" >&2; exit 2; }

bash "$ROOT/scripts/release/generate_latest_json.sh" "$DIST"
jq -e '.schema=="hackme.release.latest.v1"
  and (.version|length)>0
  and ([.platforms[]|select(.id=="linux")]|length)==1
  and (.platforms[]|select(.id=="linux")|.sha256|length)==64' \
  "$DIST/latest.json" >/dev/null
# An rc version must not publish channel=stable. The live rc20 feed did that.
if [[ "$VERSION" == *-* ]]; then
  jq -e '.channel=="rc"' "$DIST/latest.json" >/dev/null
else
  jq -e '.channel=="stable"' "$DIST/latest.json" >/dev/null
fi
jq -e '.' "$ROOT/dist/latest.json" >/dev/null

# Rewrite URLs to file:// for offline test
LATEST="$DIST/latest.json"
LINUX_TAR="$DIST/hackme_${VERSION}_linux.tar.gz"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

jq --arg url "file://${LINUX_TAR}" --arg mirror "file://${LINUX_TAR}" \
  '(.platforms[] | select(.id=="linux") | .url) = $url
   | (.platforms[] | select(.id=="linux") | .mirror_url) = $mirror' \
  "$LATEST" >"$TMP/latest.json"

INSTALL="$TMP/install"
mkdir -p "$INSTALL/data" "$INSTALL/logs"
echo "SECRET_SHOULD_SURVIVE=1" >"$INSTALL/.env"
echo "old-binary" >"$INSTALL/hackme"
chmod +x "$INSTALL/hackme"
echo "version=0.0.0-old" >"$INSTALL/BUILD_INFO.txt"

# The updater defaults to HACKME_UPDATE_SIG_MODE=require, so this synthetic
# latest.json needs a signature or the gate would only ever prove that an
# unsigned update is refused. Sign it with an ephemeral key and point the
# verifier at the matching pubkey: that exercises the real verify path without
# the production private key ever being on a test machine.
echo "[gate] sign synthetic latest.json (ephemeral key)"
openssl genpkey -algorithm ed25519 -out "${TMP}/test_update.key" 2>/dev/null
openssl pkey -in "${TMP}/test_update.key" -pubout -out "${TMP}/test_update.pub.pem" 2>/dev/null
openssl pkeyutl -sign -inkey "${TMP}/test_update.key" -rawin \
  -in "${TMP}/latest.json" -out "${TMP}/latest.json.sig"
[[ -s "${TMP}/latest.json.sig" ]] || { echo "[gate] FAIL could not sign latest.json" >&2; exit 1; }
export HACKME_UPDATE_PUBKEY="${TMP}/test_update.pub.pem"

echo "[gate] dry-run"
HACKME_LATEST_URL="file://${TMP}/latest.json" \
  bash "$ROOT/scripts/ops/update_hackme_miner.sh" --install-dir "$INSTALL" --dry-run --force

echo "[gate] real update"
HACKME_LATEST_URL="file://${TMP}/latest.json" \
  bash "$ROOT/scripts/ops/update_hackme_miner.sh" --install-dir "$INSTALL" --force

# And prove the default actually fails closed: a tampered signature must stop it.
echo "[gate] tampered signature must be refused"
printf 'x' | dd of="${TMP}/latest.json.sig" bs=1 seek=3 conv=notrunc status=none
if HACKME_LATEST_URL="file://${TMP}/latest.json" \
   bash "$ROOT/scripts/ops/update_hackme_miner.sh" --install-dir "$INSTALL" --dry-run --force >/dev/null 2>&1; then
  echo "[gate] FAIL updater accepted a bad signature" >&2
  exit 1
fi
echo "[gate] PASS bad signature refused"
# Restore a valid signature so the remaining steps test the normal path.
openssl pkeyutl -sign -inkey "${TMP}/test_update.key" -rawin \
  -in "${TMP}/latest.json" -out "${TMP}/latest.json.sig"

[[ -x "$INSTALL/hackme" ]] || { echo "[gate] FAIL hackme missing" >&2; exit 1; }
grep -q 'SECRET_SHOULD_SURVIVE=1' "$INSTALL/.env" || { echo "[gate] FAIL .env wiped" >&2; exit 1; }
[[ -d "$INSTALL/data" && -d "$INSTALL/logs" ]] || { echo "[gate] FAIL data/logs wiped" >&2; exit 1; }
grep -q "version=${VERSION}" "$INSTALL/BUILD_INFO.txt" || { echo "[gate] FAIL BUILD_INFO" >&2; exit 1; }
if grep -q 'old-binary' "$INSTALL/hackme" 2>/dev/null; then
  echo "[gate] FAIL hackme still stub" >&2
  exit 1
fi
[[ -d "$INSTALL/previous" ]] || { echo "[gate] FAIL no previous backup" >&2; exit 1; }
[[ -x "$INSTALL/hackme-update-verify" ]] || { echo "[gate] FAIL updater did not install hackme-update-verify" >&2; exit 1; }

echo "[gate] idempotent (same version)"
HACKME_LATEST_URL="file://${TMP}/latest.json" \
  bash "$ROOT/scripts/ops/update_hackme_miner.sh" --install-dir "$INSTALL"

echo "[gate] interrupted update restores the previous binary"
echo "version=0.0.0-force" >"$INSTALL/BUILD_INFO.txt"
echo "rollback-stub" >"$INSTALL/hackme"
chmod +x "$INSTALL/hackme"
set +e
HACKME_LATEST_URL="file://${TMP}/latest.json" HACKME_UPDATE_TEST_FAIL_AFTER_REPLACE=1 \
  bash "$ROOT/scripts/ops/update_hackme_miner.sh" --install-dir "$INSTALL" --force
fail_rc=$?
set -e
[[ "$fail_rc" -ne 0 ]] || { echo "[gate] FAIL expected interrupt" >&2; exit 1; }
grep -q 'rollback-stub' "$INSTALL/hackme" || { echo "[gate] FAIL interrupt did not restore hackme" >&2; exit 1; }
[[ ! -f "$INSTALL/.hackme-update-in-progress" ]] || { echo "[gate] FAIL interrupt marker left behind" >&2; exit 1; }
echo "[gate] PASS interrupt restored previous binary"
# Put the updated binary back for the remaining checks.
HACKME_LATEST_URL="file://${TMP}/latest.json" \
  bash "$ROOT/scripts/ops/update_hackme_miner.sh" --install-dir "$INSTALL" --force

echo "[gate] bad sha rejected"
jq '(.platforms[]|select(.id=="linux")|.sha256)="0"*64' "$TMP/latest.json" >"$TMP/latest-bad.json"
openssl pkeyutl -sign -inkey "${TMP}/test_update.key" -rawin \
  -in "$TMP/latest-bad.json" -out "$TMP/latest-bad.json.sig"
# force different local so it attempts download
echo "version=0.0.0-force" >"$INSTALL/BUILD_INFO.txt"
set +e
HACKME_LATEST_URL="file://${TMP}/latest-bad.json" \
  bash "$ROOT/scripts/ops/update_hackme_miner.sh" --install-dir "$INSTALL" --force
bad_rc=$?
set -e
[[ "$bad_rc" -ne 0 ]] || { echo "[gate] FAIL expected SHA mismatch" >&2; exit 1; }
grep -q 'SECRET_SHOULD_SURVIVE=1' "$INSTALL/.env" || { echo "[gate] FAIL .env after bad sha" >&2; exit 1; }

echo "[gate] O1 wrapper"
mkdir -p "$TMP/opt/hackme"
echo "OS_SECRET=1" >"$TMP/opt/hackme/.env"
echo "version=old" >"$TMP/opt/hackme/BUILD_INFO.txt"
echo stub >"$TMP/opt/hackme/hackme"
chmod +x "$TMP/opt/hackme/hackme"
HACKME_LATEST_URL="file://${TMP}/latest.json" HACKME_INSTALL_DIR="$TMP/opt/hackme" \
  bash "$ROOT/scripts/ops/update_hackme_os_binaries.sh" --force
grep -q 'OS_SECRET=1' "$TMP/opt/hackme/.env"
[[ -x "$TMP/opt/hackme/hackme" ]]

echo "[gate] L2 deb staging (nfpm optional)"
# Skip full nfpm rebuild here if apt_deb_gate already ran; keep optional smoke.
if command -v nfpm >/dev/null 2>&1 && [[ "${UPDATE_GATE_BUILD_DEB:-0}" == "1" ]]; then
  bash "$ROOT/scripts/release/linux/build_deb_from_dist.sh" "$DIST" || true
fi

echo "[gate] PASS update channel L1+ (linux/O1/schema/sha) version=$VERSION"
