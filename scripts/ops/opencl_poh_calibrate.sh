#!/usr/bin/env bash
# Calibrate the OpenCL PoH kernel on this host and print what to set.
#
#   bash scripts/ops/opencl_poh_calibrate.sh [backend]
#
# Why this exists: the first numbers anyone reads off this kernel are usually
# wrong, in both directions.
#
#   * The default modulus is small, so the search finds a hit in the first chunk
#     and the host loop stops. Dividing the requested batch by the wall clock then
#     reports a throughput the GPU never delivered - a 2^30 batch "measured"
#     35 GH/s while hashing one chunk. -mod far above the batch forces a full scan,
#     and blake3bench prints scanned= when a run stopped early.
#
#   * Short samples on an unlocked card measure boost, not the kernel. The same
#     configuration read 6.8 GH/s cold and 5.2 GH/s warm. A batch large enough to
#     keep the GPU busy for seconds, several samples, and a median with the spread
#     next to it are what make two numbers comparable. Treat anything under a few
#     percent as noise unless the spread is well under it.
#
# A second GPU consumer invalidates everything: stop local miners first.
#   systemctl --user stop hackme-kapa-worker.service   # or whatever runs here
set -euo pipefail

BACKEND="${1:-opencl}"
BATCH="${BATCH:-$((1 << 34))}"
# A modulus far above the batch means no nonce can satisfy it, so the full range
# is scanned and the figure is real work per second.
MOD="${MOD:-1099511627791}"
SAMPLES="${SAMPLES:-2}"

cd "$(dirname "$0")/../.."
BIN="$(mktemp -d)/blake3bench"
echo "[calibrate] building blake3bench -tags opencl"
go build -tags opencl -o "$BIN" ./cmd/blake3bench

run() { # run <label> <env assignments...>
  local label="$1"; shift
  local out
  out="$(env "$@" "$BIN" -backend "$BACKEND" -batch "$BATCH" -mod "$MOD" -samples "$SAMPLES" 2>&1 || true)"
  report "$label" "$out"
}

report() { # shared by short-prefix and mining-prefix measurements
  local label="$1" out="$2"
  local med spread note=""
  med="$(grep -oE 'MEDIAN_GHS=[0-9.]+' <<<"$out" | cut -d= -f2 || true)"
  spread="$(grep -oE 'spread=[0-9.]+' <<<"$out" | cut -d= -f2 || true)"
  # The accelerator falls back to base options when the driver rejects the ones
  # asked for. Printing that number under the rejected label would be reporting
  # one configuration's speed as another's - the exact mistake this script
  # exists to stop. Say so instead, and keep the row out of the comparison.
  if grep -q "driver rejected build opts" <<<"$out"; then
    note="  REJECTED by driver - this is the fallback, not the row's label"
  fi
  if grep -q "must not define BLAKE3_NONCES_PER_THREAD" <<<"$out"; then
    note="  IGNORED - use HACKME_OPENCL_NPT, not -D in build opts"
  fi
  # Labels above describe the requested environment. The accelerator label
  # reports the selected device's effective shape, including safety overrides.
  local effective
  effective="$(grep -oE 'launch_npt=[0-9]+ launch_local=[0-9]+' <<<"$out" | sort -u | tr '\n' ' ' || true)"
  if [[ -n "$effective" ]]; then
    note="  effective: ${effective% }$note"
  fi
  printf '%-44s %8s GH/s  ±%s%%%s\n' "$label" "${med:-FAILED}" "${spread:-?}" "$note"
}

if command -v nvidia-smi >/dev/null 2>&1; then
  echo "[calibrate] GPU state before: $(nvidia-smi --query-gpu=name,clocks.sm,temperature.gpu,utilization.gpu --format=csv,noheader 2>/dev/null | head -1)"
  # nvidia-smi can be installed on a host whose NVIDIA device is absent or
  # unreachable. Under set -euo pipefail a failing query here would end the run
  # before it starts, on a machine whose OpenCL device works fine.
  busy="$(nvidia-smi --query-compute-apps=process_name --format=csv,noheader 2>/dev/null | head -3 || true)"
  if [[ -n "$busy" ]]; then
    echo "[calibrate] WARNING: something else is on the GPU, numbers will be meaningless:" >&2
    echo "$busy" >&2
  fi
fi

echo
echo "== build options =="
run "stock (no vendor flags)" HACKME_OPENCL_BUILD_OPTS=none
run "built-in default for this vendor"
for rr in 32 40 48 64; do
  run "opt-level=3 maxrregcount=$rr" "HACKME_OPENCL_BUILD_OPTS=-cl-nv-opt-level=3 -cl-nv-maxrregcount=$rr"
done

echo
echo "== launch shape (blake3bench default prefix, the slow kernel) =="
for npt in 1 2 8 32; do
  for loc in 0 128 256; do
    run "nonces/thread=$npt local=$loc" "HACKME_OPENCL_NPT=$npt" "HACKME_OPENCL_LOCAL=$loc"
  done
done

echo
echo "== path a live claim hashes (64-hex tip + miner address) =="
# The grid above times blake3bench's short default prefix. A claim hashes a
# 64-char tip plus the miner address, and that is a different kernel path.
# On polaris the launch shape moved this path and left the short one flat.
PREV=0000000000000000000000000000000000000000000000000000000000000000
MINER=HMC-73bdd7dd362e93d1
mine() { # mine <label> <env assignments...>
  local label="$1"; shift
  local out
  out="$(env "$@" "$BIN" -backend "$BACKEND" -batch "$BATCH" -mod "$MOD" -samples "$SAMPLES" -prev "$PREV" -miner "$MINER" 2>&1 || true)"
  report "$label" "$out"
}
mine "old launch npt=2 local=0" HACKME_OPENCL_NPT=2 HACKME_OPENCL_LOCAL=0
mine "polaris launch npt=32 local=64" HACKME_OPENCL_NPT=32 HACKME_OPENCL_LOCAL=64

cat <<'NOTE'

Reading this: pick the best line only if it beats the others by more than their
spread. On the RTX 5060 Ti this was written against, the launch shape made no
difference at all (every combination within 1%) and only the build options moved
the number, so do not assume nonces/thread matters on a given card - measure.
On an RX 580 (polaris10, rusticl) the mining-prefix rows are the ones that move.

To keep a value, put it in the worker's environment:
  HACKME_OPENCL_BUILD_OPTS, HACKME_OPENCL_NPT, HACKME_OPENCL_LOCAL
NOTE
