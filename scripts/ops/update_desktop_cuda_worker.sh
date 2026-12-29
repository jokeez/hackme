#!/usr/bin/env bash
# Documented build-and-update path for the desktop CUDA finder (worker-kapa-pc).
# Builds from THIS checkout, refuses a binary that cannot sign claims, installs
# atomically, and optionally restarts only the user unit.
#
#   bash scripts/ops/update_desktop_cuda_worker.sh
#   RESTART=1 bash scripts/ops/update_desktop_cuda_worker.sh
#
# Env:
#   GO                 go binary (default: PATH go, or /home/kapa/sdk/go1.25.0/bin/go)
#   INSTALL_BIN        destination binary (default: $ROOT/bin/workerpoh-cuda)
#   UNIT               systemd --user unit (default: hackme-kapa-worker.service)
#   RESTART            1 to daemon-reload + restart UNIT after install
#   WORKER_LOG         log to confirm submits after restart (optional)
#
# Does not print COORD_TOKEN. Does not touch named-fleet units. Does not run
# desktop_worker_reset.sh.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

if [[ -x /home/kapa/sdk/go1.25.0/bin/go ]]; then
  export PATH="/home/kapa/sdk/go1.25.0/bin:${PATH}"
fi
if [[ -n "${GO:-}" ]]; then
  export PATH="$(dirname "$GO"):${PATH}"
fi

INSTALL_BIN="${INSTALL_BIN:-$ROOT/bin/workerpoh-cuda}"
UNIT="${UNIT:-hackme-kapa-worker.service}"
RESTART="${RESTART:-0}"
CHECK="$ROOT/scripts/ops/check_workerpoh_claim_sign.sh"

echo "[update-cuda-worker] go=$(command -v go) $($(command -v go) version 2>/dev/null || true)"
bash "$ROOT/scripts/ops/build_cuda_worker.sh"
BUILT="$ROOT/bin/workerpoh-cuda"
bash "$CHECK" "$BUILT"

install_dir="$(dirname "$INSTALL_BIN")"
mkdir -p "$install_dir"
tmp="${INSTALL_BIN}.new.$$"
cp -f "$BUILT" "$tmp"
chmod 755 "$tmp"
bash "$CHECK" "$tmp"
mv -f "$tmp" "$INSTALL_BIN"
# Keep the unadorned name pointing at the CUDA finder when we installed there.
if [[ "$INSTALL_BIN" == "$ROOT/bin/workerpoh-cuda" ]]; then
  ln -sfn workerpoh-cuda "$ROOT/bin/workerpoh"
fi
echo "[update-cuda-worker] installed $INSTALL_BIN ($(stat -c '%y %s' "$INSTALL_BIN" 2>/dev/null || ls -l "$INSTALL_BIN"))"

if [[ "$RESTART" == "1" ]]; then
  if ! command -v systemctl >/dev/null 2>&1; then
    echo "[update-cuda-worker] systemctl missing; start the worker yourself" >&2
    exit 1
  fi
  systemctl --user daemon-reload
  systemctl --user restart "$UNIT"
  sleep 2
  systemctl --user is-active "$UNIT"
  echo "[update-cuda-worker] restarted $UNIT (token stays in the EnvironmentFile, not argv)"
fi
