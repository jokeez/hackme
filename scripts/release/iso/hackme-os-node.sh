#!/usr/bin/env bash
# Start the local HackMe dashboard node on HackMe OS (127.0.0.1:8080).
set -euo pipefail

ROOT="${HACKME_ROOT:-/opt/hackme}"
DATA="${HACKME_DATA_DIR:-/var/lib/hackme/node}"
TOKEN_FILE="${DATA}/admin.token"
mkdir -p "$DATA"
chmod 700 "$DATA"

if [[ ! -s "$TOKEN_FILE" ]]; then
  umask 077
  openssl rand -hex 24 >"$TOKEN_FILE"
fi
chmod 600 "$TOKEN_FILE"

export HACKME_DATA_DIR="$DATA"
export HACKME_BIND_ADDR="127.0.0.1:8080"
export HACKME_DESKTOP_MODE=1
export HACKME_DESKTOP_EXPOSE_ADMIN_TOKEN=1
export HACKME_ADMIN_TOKEN
HACKME_ADMIN_TOKEN="$(tr -d '\r\n' <"$TOKEN_FILE")"
export HACKME_REQUIRE_ADMIN_TOKEN=1
if [[ -z "${HACKME_CANONICAL_CHAIN_URL:-}" && -z "${HACKME_PUBLIC_AUTHORITY_BASE:-}" ]]; then
  _iso_picker="${ROOT}/scripts/release/linux/pick_hackme_public_endpoints.sh"
  if [[ -f "$_iso_picker" ]]; then
    # shellcheck source=../linux/pick_hackme_public_endpoints.sh
    source "$_iso_picker"
    hackme_pick_public_endpoints "https://hackme.tech" "https://hackme.tech/pool/coordinator"
    export HACKME_CANONICAL_CHAIN_URL="$HACKME_PICK_PUBLIC_BASE"
    export HACKME_PUBLIC_AUTHORITY_BASE="$HACKME_PICK_PUBLIC_BASE"
  fi
  unset _iso_picker
fi
export HACKME_CANONICAL_CHAIN_URL="${HACKME_CANONICAL_CHAIN_URL:-https://hackme.tech}"
export HACKME_PUBLIC_AUTHORITY_BASE="${HACKME_PUBLIC_AUTHORITY_BASE:-https://hackme.tech}"

serial_note() {
  [[ -w /dev/ttyS0 ]] && echo "[hackme-os] $*" >/dev/ttyS0 || true
}
serial_note "dashboard node start"
mkdir -p /var/log/hackme
cd "$ROOT"
"${ROOT}/bin/hackme" >>/var/log/hackme/node.log 2>&1 &
node_pid=$!
ready=0
for _ in $(seq 1 40); do
  if ! kill -0 "$node_pid" 2>/dev/null; then
    serial_note "dashboard node exited before listen"
    wait "$node_pid" || true
    exit 1
  fi
  if curl -fsS --max-time 1 http://127.0.0.1:8080/ >/dev/null 2>&1; then
    ready=1
    break
  fi
  sleep 0.5
done
if [[ "$ready" == 1 ]]; then
  serial_note "dashboard node listening"
else
  serial_note "dashboard node not listening yet"
fi
wait "$node_pid"
status=$?
serial_note "dashboard node exited ${status}"
exit "$status"
