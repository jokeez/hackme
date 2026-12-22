#!/usr/bin/env bash
# Local gate: the season file is the single source of truth for the winter season.
#
# This exists because of a real defect: the season was re-priced and moved from
# 20 December to the 5th in season-frost-27.json, while four hand-written date
# strings across three pages, the opening card in winter.js, the built-in
# envelope fallback and the page's own meta description all kept the old values.
# Every one of those is copy a visitor reads before they read the JSON.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=scripts/tests/common.sh
source "$ROOT/scripts/tests/common.sh"

SEASON="$ROOT/web/site/assets/season-frost-27.json"
failures=0

check() {
  local label="$1" ok="$2" detail="${3:-}"
  if [[ "$ok" == "1" ]]; then
    pass "$label"
  else
    fail_msg "$label${detail:+ — $detail}"
    failures=$((failures + 1))
  fi
}

echo "[season-copy] $SEASON"
[[ -s "$SEASON" ]] || {
  fail_msg "season file missing: $SEASON"
  exit 1
}

# Everything below is derived from the file, never restated here: a gate that
# hardcodes the dates has to be edited in lockstep with what it guards, which is
# the same failure it is meant to catch.
set +e
report="$(python3 "$ROOT/scripts/tests/lib/season_copy_check.py" "$ROOT")"
check_rc=$?
set -e
if [[ -z "$report" ]]; then
  fail_msg "season copy check failed to run"
  exit 1
fi
if [[ "$check_rc" -ne 0 && "$check_rc" -ne 1 ]]; then
  fail_msg "season copy check failed to run"
  exit 1
fi
while IFS=$'\t' read -r status label detail; do
  [[ -n "$status" ]] || continue
  check "$label" "$status" "$detail"
done <<<"$report"

if [[ "$failures" -gt 0 ]]; then
  fail_msg "[season-copy] FAIL ($failures)"
  exit 1
fi
echo "[season-copy] OK"
