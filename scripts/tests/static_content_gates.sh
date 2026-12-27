#!/usr/bin/env bash
# Static content gates: public copy and docs must agree with the data and the
# deployment they describe. No node, no tokens, no network — safe in CI.
#
# These gates exist because every one of them caught a real defect that had
# already been written, reviewed and in two cases nearly deployed. A gate that
# nothing runs is a comment, so this runner is wired into CI; add new static
# content gates here rather than leaving them for someone to remember.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

GATES=(
  scripts/tests/season_copy_gate.sh
  scripts/tests/site_b2b_content_gate.sh
  scripts/tests/docs_hms_state_gate.sh
  scripts/tests/nginx_dist_secret_deny_gate.sh
  scripts/tests/nginx_public_ci_hunt_gate.sh
  scripts/tests/nginx_public_explorer_live_gate.sh
)

failures=0
for g in "${GATES[@]}"; do
  if [[ ! -x "$ROOT/$g" ]]; then
    # Fail loudly: a missing gate is the failure mode this runner is for.
    echo "[static-content] FATAL: $g is missing or not executable" >&2
    exit 1
  fi
  echo "[static-content] === $g ==="
  if bash "$ROOT/$g"; then
    echo "[static-content] PASS $g"
  else
    echo "[static-content] FAIL $g" >&2
    failures=$((failures + 1))
  fi
done

if [[ "$failures" -gt 0 ]]; then
  echo "[static-content] FAIL ($failures of ${#GATES[@]})" >&2
  exit 1
fi
echo "[static-content] OK (${#GATES[@]} gates)"
