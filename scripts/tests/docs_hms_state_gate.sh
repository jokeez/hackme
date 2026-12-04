#!/usr/bin/env bash
# Keep the HMS docs honest about what is actually on the hub.
#
#   bash scripts/tests/docs_hms_state_gate.sh
#
# HMS_BACKEND.md said "HMS is not deployed on the hub VPS" for weeks while
# hackme-hms-coordinator was running there and the chain carried the 105,000 HMS
# genesis float. The claim that matters is narrower and still true - the lane is
# not *enabled* - so this checks the docs do not widen it back into "not
# deployed" or "not on the hub", which hides a running service and understates
# what exists on chain.
#
# Deliberately a text check, not a probe: the gate has to pass in CI with no hub
# to reach.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"
fail=0

# Matching runs over whole paragraphs, not lines: an editor re-wrapping one of
# these sentences across two lines would otherwise walk straight past the gate.
CLAIM="$ROOT/scripts/tests/lib/docs_claim_check.py"

bad_claim() { # bad_claim <file> <regex> <why>
  local out
  if out="$(python3 "$CLAIM" forbid "$2" "$1")"; then
    return 0
  fi
  echo "[docs-hms] FAIL: $1 claims $3" >&2
  [[ -n "$out" ]] && printf '%s\n' "$out" >&2
  fail=1
}

# "not deployed" / "not on the hub" are the wrong claims; "not enabled" is right.
for f in docs/HMS_BACKEND.md docs/HMS_PUBLIC_ROADMAP.md docs/HMS_TOKENOMICS.md \
         docs/TOKEN_ALLOCATION_AND_VESTING.md; do
  [[ -f "$f" ]] || continue
  bad_claim "$f" 'HMS is \*\*not deployed\*\*|not deployed on the hub|nothing HMS (runs|is running)' \
    'HMS is not deployed on the hub — the coordinator runs there'
  bad_claim "$f" 'not live on hub yet|genesis float.*not on (the )?hub' \
    'the genesis float is not on the hub — it is minted on the hub chain'
done

# And the true claim must still be stated somewhere, or the docs lose the point.
if ! python3 "$CLAIM" require 'lane is \*\*not enabled\*\*|not enabled on hackme\.tech|HACKME_HMS_LANE_ENABLED` is unset' \
     docs/HMS_BACKEND.md docs/HMS_PUBLIC_ROADMAP.md >/dev/null; then
  echo "[docs-hms] FAIL: no document says the HMS lane is not enabled" >&2
  fail=1
fi

if [[ "$fail" != "0" ]]; then
  echo "[docs-hms] see scripts/tests/docs_hms_state_gate.sh for what the docs may and may not claim" >&2
  exit 1
fi
echo "[docs-hms] PASS: HMS docs match what is on the hub"
