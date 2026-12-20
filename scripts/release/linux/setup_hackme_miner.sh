#!/usr/bin/env bash
# One-time setup for the Linux release bundle (no Go toolchain required).
set -euo pipefail

INSTALL_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$INSTALL_DIR"

ENV_FILE="${ENV_FILE:-$INSTALL_DIR/.env}"
POOL_FILE="$INSTALL_DIR/pool.miner.token"

if [[ ! -x "$INSTALL_DIR/hackme" ]]; then
  echo "[setup] hackme binary missing in $INSTALL_DIR" >&2
  exit 1
fi
if [[ ! -f "$POOL_FILE" ]]; then
  echo "[setup] pool.miner.token missing — download a fresh bundle from https://hackme.tech/downloads.html" >&2
  exit 1
fi

POOL_TOKEN="$(tr -d '\r\n' <"$POOL_FILE")"
if [[ -z "$POOL_TOKEN" || "$POOL_TOKEN" == "REPLACE_WITH_POOL_TOKEN" ]]; then
  echo "[setup] pool.miner.token is empty or placeholder" >&2
  exit 1
fi

admin=""
if [[ -f "$ENV_FILE" ]]; then
  admin="$(grep -E '^HACKME_ADMIN_TOKEN=' "$ENV_FILE" | head -n1 | cut -d= -f2- | tr -d '\r' || true)"
fi
if [[ -z "$admin" ]]; then
  if command -v openssl >/dev/null 2>&1; then
    admin="$(openssl rand -hex 24)"
  else
    admin="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  fi
fi

export HACKME_REPO_ROOT="$INSTALL_DIR"
# Prefer bundled NVRTC before probing CUDA worker.
if [[ -e "$INSTALL_DIR/lib/libnvrtc.so.12" || -e "$INSTALL_DIR/lib/libnvrtc.so" ]]; then
  export LD_LIBRARY_PATH="${INSTALL_DIR}/lib${LD_LIBRARY_PATH:+:${LD_LIBRARY_PATH}}"
fi
GPU_BACKEND="auto"
if [[ -x "$INSTALL_DIR/detect_gpu_backend.sh" ]]; then
  GPU_BACKEND="$(HACKME_GPU_BACKEND=auto bash "$INSTALL_DIR/detect_gpu_backend.sh" 2>/dev/null || echo auto)"
fi
case "${GPU_BACKEND}" in
  cuda|opencl|cpu|auto) ;;
  *) GPU_BACKEND="auto" ;;
esac
# Never persist cuda without the binary present in this bundle.
if [[ "$GPU_BACKEND" == "cuda" && ! -x "$INSTALL_DIR/bin/workerpoh-cuda" && ! -x "$INSTALL_DIR/workerpoh-cuda" ]]; then
  GPU_BACKEND="auto"
fi

mkdir -p "$INSTALL_DIR/logs" "$INSTALL_DIR/data"
chmod 700 "$INSTALL_DIR/data" 2>/dev/null || true
bash "$INSTALL_DIR/fix_miner_layout.sh" 2>/dev/null || true

PUBLIC_BASE="https://hackme.tech"
COORD_URL="https://hackme.tech/pool/coordinator"
PICKER="$INSTALL_DIR/pick_hackme_public_endpoints.sh"
if [[ -f "$PICKER" ]]; then
  # shellcheck source=pick_hackme_public_endpoints.sh
  source "$PICKER"
  hackme_pick_public_endpoints "$PUBLIC_BASE" "$COORD_URL"
  PUBLIC_BASE="$HACKME_PICK_PUBLIC_BASE"
  COORD_URL="$HACKME_PICK_COORD_URL"
fi

cat >"$ENV_FILE" <<EOF
HACKME_BIND_ADDR=127.0.0.1:8080
HACKME_ADMIN_TOKEN=${admin}
HACKME_REQUIRE_ADMIN_TOKEN=1
HACKME_DESKTOP_MODE=1
HACKME_INTEGRATOR_SELF_REGISTER=1
HACKME_PUBLIC_AUTHORITY_BASE=${PUBLIC_BASE}
HACKME_CANONICAL_CHAIN_URL=${PUBLIC_BASE}
HACKME_POOL_COORDINATOR_TOKEN=${POOL_TOKEN}
HACKME_GPU_BACKEND=${GPU_BACKEND}
# External/systemd workers: set HACKME_WORKER_WATCHDOG=0 and WORKER_AUTOSTART=0 in your unit.
HACKME_WORKER_WATCHDOG=1
WORKER_AUTOSTART=1
HACKME_WORKER_LOCK_DIR=${INSTALL_DIR}/logs
HACKME_WORKER_HEARTBEAT_STALE_SEC=180
HACKME_WORKER_HEARTBEAT_GRACE_SEC=120
# Worker pool token is not hub admin — keep settle pull off (parity with Windows write_hackme_env.ps1).
HACKME_FUZZ_SETTLE_PULL=0
# Stock hybrid: PoH + Dig/Hunt fuzz in one desktop process (parity with Windows write_hackme_env.ps1).
HACKME_WORKER_HYBRID_FUZZ=1
HACKME_WORKER_HYBRID_FUZZ_MODE=inline
HACKME_WORKER_SIGN_SUBMITS=1
# GPU desktop: prefer public coordinator (no hardcoded LAN IP — Vast/fresh installs must work OOTB).
HACKME_DESKTOP_GPU_POOL=1
HACKME_POOL_COORDINATOR_URL=${COORD_URL}
HACKME_DATA_DIR=${INSTALL_DIR}/data
DESKTOP_PROFILE=worker
EOF
chmod 600 "$ENV_FILE" 2>/dev/null || true

echo "[setup] wrote $ENV_FILE (GPU backend: ${GPU_BACKEND})"
echo "[setup] run: bash start_hackme_miner.sh"
