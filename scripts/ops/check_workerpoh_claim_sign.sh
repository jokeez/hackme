#!/usr/bin/env bash
# Refuse a workerpoh binary that cannot sign pool claims.
# Old CUDA builds signed submits but omitted claim_nonce / claim signatures.
# After a coordinator IP change those workers fail with claim_signature_required
# and the chain can stall even while the process still looks "running".
#
#   bash scripts/ops/check_workerpoh_claim_sign.sh bin/workerpoh-cuda
set -euo pipefail

BIN="${1:-}"
if [[ -z "$BIN" || ! -f "$BIN" ]]; then
  echo "usage: $0 /path/to/workerpoh-cuda" >&2
  exit 2
fi
if [[ ! -x "$BIN" ]]; then
  echo "[claim-sign] not executable: $BIN" >&2
  exit 1
fi

# The JSON field is compiled into current workerpoh. Do not print process argv.
if command -v strings >/dev/null 2>&1; then
  if ! strings "$BIN" | grep -F 'json:"claim_nonce"' >/dev/null; then
    echo "[claim-sign] $BIN has no claim_nonce field — rebuild with scripts/ops/build_cuda_worker.sh" >&2
    exit 1
  fi
else
  echo "[claim-sign] strings(1) is required to inspect $BIN" >&2
  exit 1
fi

echo "[claim-sign] OK: $BIN includes claim_nonce"
