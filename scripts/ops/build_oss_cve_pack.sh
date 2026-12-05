#!/usr/bin/env bash
# Build OSS CVE upstream ASAN drivers (clone + clang).
#   TARGETS=cmark,miniz bash scripts/ops/build_oss_cve_pack.sh
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

command -v clang >/dev/null || { echo "[oss-cve-pack] need clang" >&2; exit 1; }
command -v git >/dev/null || { echo "[oss-cve-pack] need git" >&2; exit 1; }

TARGETS="${TARGETS:-}"
if [[ -n "$TARGETS" && "$TARGETS" != "all" ]]; then
  IFS=',' read -r -a IDS <<< "$TARGETS"
  RUN="TestBuildAllTargets/($(IFS='|'; echo "${IDS[*]}"))"
  echo "[oss-cve-pack] compile drivers for targets=$TARGETS"
else
  RUN="TestBuildAllTargets"
  echo "[oss-cve-pack] compile drivers for all targets"
fi

# -v because the warm-up reports a failed persistent build with t.Logf, and go
# test hides log output for a passing test. Without it the operator is told
# nothing when warming fails and the hunt silently drops to the ~100x slower
# one-shot path - the exact failure this warm-up exists to end.
#
# 50m, not 25m: the build step now also warms each target's persistent-batch
# binary, which roughly doubles the work. Every caller in this tree passes a
# specific TARGETS= and finishes in seconds, so this only matters for a manual
# full run - where the old budget would have been the thing that failed, not
# the build.
HACKME_REPO_ROOT="$ROOT" HACKME_PACK_WARM_PERSISTENT=1 go test ./internal/fuzzupstream/... -count=1 -v -run "$RUN" -timeout 50m
echo "[oss-cve-pack] PASS"
