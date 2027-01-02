#!/usr/bin/env bash
# Launcher bootstrap helper: find the 0600 secret, never print it, refuse loose modes.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../ops/desktop_open_url.sh
source "$ROOT/scripts/ops/desktop_open_url.sh"

fail() { echo "[desktop-open-url] FAIL: $*" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
DATA="$TMP/data"
mkdir -p "$DATA"
SECRET_HEX="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"
printf '%s\n' "$SECRET_HEX" >"$DATA/desktop_bootstrap.secret"
chmod 600 "$DATA/desktop_bootstrap.secret"

url="$(hackme_desktop_open_url "http://127.0.0.1:18099" "$DATA" "#ecosystem")"
[[ "$url" == *"#ecosystem&hm_boot=${SECRET_HEX}" ]] || fail "expected hash bootstrap URL"
[[ "$url" != *"hm_boot="* || "$url" == *"#"* ]] || fail "bootstrap must be in the fragment"

# Running-node discovery must not keep the '=' from HACKME_DATA_DIR=.
parsed="$(printf 'HACKME_DATA_DIR=%s\n' "$DATA" | awk -F= '/^HACKME_DATA_DIR=/{print substr($0, index($0, "=") + 1); exit}')"
[[ "$parsed" == "$DATA" ]] || fail "HACKME_DATA_DIR parse kept '='"

# Helper stdout of open_url contains the secret; callers must not echo it.
# Confirm find + read work and a world-readable file is ignored.
chmod 644 "$DATA/desktop_bootstrap.secret"
if hackme_desktop_find_secret_file "http://127.0.0.1:18099" "$DATA" >/dev/null; then
  fail "world-readable bootstrap file must be refused"
fi
chmod 600 "$DATA/desktop_bootstrap.secret"

tramp="$(hackme_desktop_write_trampoline "http://127.0.0.1:18099" "$SECRET_HEX" "#orders")"
[[ -f "$tramp" ]] || fail "trampoline missing"
mode="$(stat -c '%a' "$tramp")"
[[ "$mode" == "600" ]] || fail "trampoline mode $mode"
grep -q 'hm_boot' "$tramp" || fail "trampoline must carry bootstrap in JS"
rm -f "$tramp"

# Installed launchers must source the helper and must not hard-open a bare dashboard URL.
for f in \
  "$ROOT/scripts/release/linux/hackme_desktop_launch.sh" \
  "$ROOT/scripts/release/linux/start_hackme_orders.sh" \
  "$ROOT/scripts/release/linux/start_hackme_miner.sh" \
  "$ROOT/scripts/ops/desktop_mode_up.sh"; do
  grep -q 'desktop_open_url.sh' "$f" || fail "$f does not use desktop_open_url.sh"
  if grep -E 'xdg-open "\$\{?BASE_URL\}?/#(ecosystem|orders)"' "$f" >/dev/null; then
    fail "$f still opens a dashboard URL without bootstrap"
  fi
done
grep -q 'desktop_open_dashboard.bat' "$ROOT/scripts/release/windows/start_hackme_miner.bat" \
  || fail "Windows miner launcher missing bootstrap helper"
grep -q 'dashboard_url' "$ROOT/scripts/release/iso/hackme-os-kiosk-gate.py" \
  || fail "HackMe OS kiosk gate must open the dashboard with bootstrap"

echo "[desktop-open-url] PASS"
