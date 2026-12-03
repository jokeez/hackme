#!/usr/bin/env bash
# Gate: Dig depth enhancements — power scheduling, external seeds, report profile.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

go test -count=1 ./internal/fuzzingcli -run 'TestApplyDig|TestFinalizeDig|TestDigDepth|TestLoadDig|TestMergeDig' -timeout 3m
go test -count=1 . -run 'TestBuildHumanSummaryAndVerdict' -timeout 2m

# This ran with both its output and its exit code discarded, so the nested gate
# could fail outright and dig_depth_gate would still print PASS. Either the
# result matters or the line does not belong; it matters, so it is checked. Output
# stays quiet while it passes, and is shown when it does not.
if ! corpus_log="$(bash "$ROOT/scripts/tests/hunt_corpus_import_gate.sh" 2>&1)"; then
  echo "$corpus_log" >&2
  echo "[dig-depth-gate] FAIL: hunt_corpus_import_gate" >&2
  exit 1
fi
go test -count=1 ./internal/fuzzingcli -run TestApplyPackConfigSecrets -timeout 2m

echo "[dig-depth-gate] PASS"
