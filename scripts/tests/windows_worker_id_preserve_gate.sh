#!/usr/bin/env bash
# Upgrade must keep WORKER_ID when the desktop node seed already exists.
# The old check looked only for miner_submit_ed25519_seed.hex and minted a new id.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SRC="$ROOT/scripts/release/windows/write_hackme_env.ps1"
grep -q 'data\\node_ed25519.seed' "$SRC" || { echo "[worker-id] missing node seed check" >&2; exit 1; }
grep -q '\$existingWid -and \$hasSeed' "$SRC" || { echo "[worker-id] WORKER_ID is not preserved from existing seed" >&2; exit 1; }
if grep -q 'miner_submit_ed25519_seed.hex")) { \$freshIdentity = \$true }' "$SRC"; then
  echo "[worker-id] fresh identity still keys only off miner_submit seed" >&2
  exit 1
fi
if grep -q 'Admin token (dashboard):' "$SRC"; then
  echo "[worker-id] write_hackme_env still prints the admin token" >&2
  exit 1
fi
echo "[worker-id] PASS"
