#!/usr/bin/env bash
# The Hardware tune helper must reject anything except the clock and power ops.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HELPER="$ROOT/scripts/release/linux/hackme-nvidia-tune.sh"
fail() { echo "FAIL: $*" >&2; exit 1; }

bash "$HELPER" -i 0 -pl 180 >/tmp/hackme-tune-helper.out 2>&1 && fail "non-root apply succeeded" || true
grep -q 'must run as root' /tmp/hackme-tune-helper.out || fail "non-root apply was not refused: $(cat /tmp/hackme-tune-helper.out)"

bash "$HELPER" -i 0 --query-gpu=name >/tmp/hackme-tune-helper.out 2>&1 && fail "query was accepted" || true
grep -q 'unsupported' /tmp/hackme-tune-helper.out || fail "query rejection missing: $(cat /tmp/hackme-tune-helper.out)"

bash "$HELPER" -i 0 -lgc 20 >/tmp/hackme-tune-helper.out 2>&1 && fail "low clock was accepted" || true
grep -q 'out of range' /tmp/hackme-tune-helper.out || fail "low clock rejection missing: $(cat /tmp/hackme-tune-helper.out)"

bash "$HELPER" -i abc -rgc >/tmp/hackme-tune-helper.out 2>&1 && fail "bad gpu index accepted" || true
grep -q 'numeric' /tmp/hackme-tune-helper.out || fail "gpu index rejection missing: $(cat /tmp/hackme-tune-helper.out)"

echo "PASS nvidia tune helper rejects unsafe calls"
