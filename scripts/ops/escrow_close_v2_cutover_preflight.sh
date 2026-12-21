#!/usr/bin/env bash
# Read-only escrow close/settle/reopen v2 cutover preflight.
# This script never sets HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT.
set -euo pipefail

HUB="${HUB_STATUS_URL:-http://127.0.0.1:18080/api/status}"
FOLLOWER="${FOLLOWER_STATUS_URL:-http://127.0.0.1:18084/api/status}"

need() { command -v "$1" >/dev/null 2>&1 || { echo "missing $1" >&2; exit 2; }; }
need curl
need python3

hub_json="$(curl -fsS --max-time 8 "$HUB")"
fol_json="$(curl -fsS --max-time 8 "$FOLLOWER")"

python3 - "$hub_json" "$fol_json" <<'PY'
import json, sys
hub = json.loads(sys.argv[1])
fol = json.loads(sys.argv[2])
print("hub", hub.get("version"), hub.get("commit"), "tip", hub.get("tip_height"))
print("follower", fol.get("version"), fol.get("commit"), "tip", fol.get("tip_height"))
if hub.get("commit") != fol.get("commit"):
    raise SystemExit("hub and follower commits differ")
tip = int(hub.get("tip_height") or 0)
ftip = int(fol.get("tip_height") or 0)
if abs(tip - ftip) > 2:
    raise SystemExit("hub and follower tips diverged")
print("preflight ok: same commit, tips within 2")
print("live close/settle height is not set by this script")
PY

if [[ "${HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT:-}" != "" ]]; then
  echo "refusing: close/settle height is present in this shell; unset it before a live cutover review" >&2
  exit 3
fi
echo "no activation height in this shell"
