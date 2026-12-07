#!/usr/bin/env bash
set -euo pipefail

# code_quality_audit.sh
# Lightweight static quality audit:
# - duplicate source file detection
# - single embedded dashboard (dashboard.html only; former vps twin removed)
# - duplicate large chunk signal (warning-only)
#
# Usage:
#   bash scripts/ops/code_quality_audit.sh

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT_DIR"

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || {
    echo "[code-quality-audit] missing command: $1" >&2
    exit 1
  }
}

require_cmd python3
require_cmd jq

RUN_ID="${RUN_ID:-code_quality_audit_$(date -u +%Y%m%dT%H%M%SZ)}"
OUT_DIR="${OUT_DIR:-$ROOT_DIR/reports/gates/$RUN_ID}"
mkdir -p "$OUT_DIR"

SUMMARY_JSON="$OUT_DIR/summary.json"

python3 - "$ROOT_DIR" "$SUMMARY_JSON" <<'PY'
import collections
import hashlib
import json
import os
import subprocess
import re
import sys
from pathlib import Path

root = Path(sys.argv[1])
summary_path = Path(sys.argv[2])

skip_dirs = {
    ".git", ".cursor", ".cache", "bin", "dist", "data", "logs", "tmp", "node_modules",
    "reports", "__pycache__", "data_backup_20260426_203131", "data_tmp_20260426_203243",
    # local-only trees (gitignored) — never fail the public quality gate on them
    "local_scratch", "local_social_drafts", "scripts/local", "docs/local",
    "adapters", "bounty-lab", ".venv-deploy", ".wip", ".deps", ".idea", ".vscode",
}
source_ext = {".go", ".sh", ".md", ".html", ".js", ".ts", ".css", ".json", ".yml", ".yaml"}

def git_ignored(paths):
    """Paths git ignores, asked once.

    skip_dirs carries two-component entries like "scripts/local", and the filter
    below compares against single path components, so those entries never matched
    anything: the stated intent - "never fail the public quality gate on
    local-only trees" - was not happening. A developer with a local copy of an
    ignored script got a FAIL that CI never sees, which is the fastest way to
    teach people to stop running the gate.

    Asking git is also the honest test. A file the repository ignores is not part
    of the public tree this gate judges, whatever its path looks like.
    """
    if not paths:
        return set()
    try:
        proc = subprocess.run(
            ["git", "-C", str(root), "check-ignore", "--stdin"],
            input="\n".join(paths), capture_output=True, text=True, timeout=120,
        )
    except Exception:
        return set()   # no git, or it failed: judge everything, as before
    if proc.returncode not in (0, 1):   # 1 = nothing ignored
        return set()
    return {ln.strip() for ln in proc.stdout.splitlines() if ln.strip()}

def walk_source_files():
    cand = []
    for dp, dns, fns in os.walk(root):
        dns[:] = [d for d in dns if d not in skip_dirs]
        for fn in fns:
            p = Path(dp) / fn
            rel = p.relative_to(root).as_posix()
            if any(part in rel.split("/") for part in skip_dirs):
                continue
            if p.suffix.lower() not in source_ext:
                continue
            cand.append((p, rel))
    ignored = git_ignored([rel for _, rel in cand])
    for p, rel in cand:
        if rel in ignored:
            continue
        yield p, rel

files = list(walk_source_files())

# 1) Exact duplicate source files
by_hash = collections.defaultdict(list)
for p, rel in files:
    try:
        b = p.read_bytes()
    except Exception:
        continue
    if len(b) < 64:
        continue
    by_hash[hashlib.sha256(b).hexdigest()].append(rel)

def is_intentional_mirror(group):
    """Allow exact copies that are published mirrors (apt host of ops scripts)."""
    if len(group) != 2:
        return False
    a, b = sorted(group)
    # scripts/ops/foo.sh ↔ web/site/apt/foo.sh (same basename)
    prefixes = (
        ("scripts/ops/", "web/site/apt/"),
        ("web/site/apt/", "scripts/ops/"),
    )
    for left, right in prefixes:
        if a.startswith(left) and b.startswith(right):
            return Path(a).name == Path(b).name
    # Marketplace action seed: docs/marketplace-action/ is a staging copy of the
    # standalone hackme-fuzz-action repo; files there that are byte-identical to
    # their actions/fuzz/ origin are intentional (copied verbatim into that repo).
    for a_, b_ in ((a, b), (b, a)):
        if b_.startswith("docs/marketplace-action/") and a_.startswith("actions/fuzz/"):
            if Path(a_).name == Path(b_).name:
                return True
    # go:embed copy of upstream/oss_cve_targets.json (see internal/fuzzupstream/targets.go)
    embed_catalog = {
        "internal/fuzzupstream/oss_cve_targets.json",
        "upstream/oss_cve_targets.json",
    }
    if set(group) == embed_catalog:
        return True
    return False

dup_groups = []
unexpected_dups = []
for group in by_hash.values():
    if len(group) <= 1:
        continue
    group_sorted = sorted(group)
    dup_groups.append(group_sorted)
    if is_intentional_mirror(group_sorted):
        continue
    unexpected_dups.append(group_sorted)

# 2) Embedded dashboard present
dash = root / "dashboard.html"
dashboard_hash = {}
if dash.exists():
    h1 = hashlib.sha256(dash.read_bytes()).hexdigest()
    dashboard_hash = {"dashboard_html_sha256": h1}

# 3) Duplicate large chunks warning (non-blocking)
chunk_groups = collections.defaultdict(list)
split_pat = re.compile(r"\n\s*\n+", flags=re.M)
for p, rel in files:
    try:
        s = p.read_text(encoding="utf-8", errors="ignore")
    except Exception:
        continue
    for chunk in split_pat.split(s):
        c = chunk.strip()
        if len(c) < 220:
            continue
        key = hashlib.sha1(c.encode("utf-8")).hexdigest()
        chunk_groups[key].append(rel)

dup_chunk_groups = [sorted(set(v)) for v in chunk_groups.values() if len(set(v)) > 1]
dup_chunk_groups.sort(key=lambda v: (-len(v), v))

warnings = []
if dup_chunk_groups:
    # Cap to keep summary compact.
    top = dup_chunk_groups[:20]
    warnings.append({
        "kind": "duplicate_large_chunks",
        "groups_count": len(dup_chunk_groups),
        "top_groups": top,
    })

# 4) Ephemeral Go under reports/ (breaks go test ./... locally)
report_go = []
for p, rel in files:
    if rel.startswith("reports/") and p.suffix == ".go":
        report_go.append(rel)
if report_go:
    warnings.append({
        "kind": "stale_go_under_reports",
        "files": sorted(report_go)[:30],
        "hint": "run: find reports -name sign_transfer_tmp.go -delete",
    })
fail_reasons = []
if unexpected_dups:
    fail_reasons.append("unexpected_exact_duplicate_source_files")

summary = {
    "gate": "code_quality_audit_v1",
    "pass": len(fail_reasons) == 0,
    "fail_reasons": fail_reasons,
    "metrics": {
        "source_files_scanned": len(files),
        "exact_duplicate_groups": len(dup_groups),
        "unexpected_exact_duplicate_groups": len(unexpected_dups),
        "dashboard_html_present": dash.exists(),
    },
    "details": {
        "unexpected_exact_duplicate_groups": unexpected_dups,
        "dashboard_hash": dashboard_hash,
    },
    "warnings": warnings,
}

summary_path.write_text(json.dumps(summary, indent=2), encoding="utf-8")
print(json.dumps(summary, indent=2))
sys.exit(0 if summary["pass"] else 1)
PY

echo "[code-quality-audit] summary: $SUMMARY_JSON"
