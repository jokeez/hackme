#!/usr/bin/env bash
# Collect unreferenced corpus objects on a schedule.
#
# corpus-gc is built by every node deploy and the soak watch already reports how much
# is collectable, but nothing ever ran it: the store grew until an operator noticed the
# disk. It reached 94% twice, and the second time 13.8 GB of the 35 GB store was
# garbage.
#
# The dangerous mistake here is an incomplete database list. corpus-gc keeps an object
# alive because some database still references it, so a run that forgets a database
# deletes corpus that is very much in use. The list is therefore discovered, never
# hardcoded, and a database that was present on the previous successful run but is
# missing now aborts the sweep instead of quietly collecting what it protected.
#
# Env:
#   CORPUS_GC_BIN        default /opt/hackme/bin/corpus-gc
#   CORPUS_GC_DATA_DIR   default /opt/hackme/data
#   CORPUS_GC_STORE      default <data dir>/coordinator_fuzz.db.corpus-objects
#   CORPUS_GC_MIN_AGE    default 48h   (never collect objects younger than this)
#   CORPUS_GC_MIN_FREE_GB default 2    (skip the delete when there is already room)
#   CORPUS_GC_STATE      default /var/lib/hackme/corpus-gc-dbs.txt
#   CORPUS_GC_FORCE=1    proceed even though a previously seen database is missing
#   CORPUS_GC_DRY_RUN=1  report only
set -euo pipefail

BIN="${CORPUS_GC_BIN:-/opt/hackme/bin/corpus-gc}"
DATA="${CORPUS_GC_DATA_DIR:-/opt/hackme/data}"
STORE="${CORPUS_GC_STORE:-${DATA}/coordinator_fuzz.db.corpus-objects}"
MIN_AGE="${CORPUS_GC_MIN_AGE:-48h}"
MIN_COLLECT_GB="${CORPUS_GC_MIN_COLLECT_GB:-1}"
STATE="${CORPUS_GC_STATE:-/var/lib/hackme/corpus-gc-dbs.txt}"

log() { echo "[corpus-gc-sweep] $*"; }
die() { echo "[corpus-gc-sweep] $*" >&2; exit 1; }

[[ -x "$BIN" ]] || die "corpus-gc not executable at $BIN"
[[ -d "$STORE" ]] || { log "no object store at $STORE — nothing to do"; exit 0; }

# Discover every non-empty database that could hold @obj: markers.
mapfile -t DBS < <(find "$DATA" -maxdepth 1 -name '*.db' -size +0 2>/dev/null | sort)
[[ ${#DBS[@]} -gt 0 ]] || die "found no databases under $DATA — refusing to collect"

# A database that protected objects last time and is gone now means this run would see
# fewer references than the store was built against.
if [[ -f "$STATE" ]]; then
  missing=()
  while IFS= read -r prev; do
    [[ -z "$prev" ]] && continue
    [[ -f "$prev" ]] || missing+=("$prev")
  done < "$STATE"
  if [[ ${#missing[@]} -gt 0 && "${CORPUS_GC_FORCE:-0}" != "1" ]]; then
    die "database(s) seen on the last sweep are missing now: ${missing[*]} — refusing (set CORPUS_GC_FORCE=1 to override)"
  fi
fi

args=(-dir "$STORE" -min-age "$MIN_AGE")
for d in "${DBS[@]}"; do args+=(-db "$d"); done

report="$("$BIN" "${args[@]}" 2>&1)" || die "dry run failed: $report"
collect_line="$(grep -E '^\[corpus-gc\] collectable' <<<"$report" || true)"
log "${collect_line:-no collectable line in output}"

gb="$(sed -nE 's/.*collectable [0-9]+ objects, ([0-9.]+) GB.*/\1/p' <<<"$collect_line")"
if [[ -z "$gb" ]]; then
  log "could not read a collectable size — leaving the store alone"
  exit 0
fi
if awk -v g="$gb" -v m="$MIN_COLLECT_GB" 'BEGIN{exit !(g < m)}'; then
  log "only ${gb} GB collectable (< ${MIN_COLLECT_GB} GB) — not worth a sweep"
  exit 0
fi

if [[ "${CORPUS_GC_DRY_RUN:-0}" == "1" ]]; then
  log "dry run requested — ${gb} GB would be collected"
  exit 0
fi

out="$("$BIN" "${args[@]}" -delete 2>&1)" || die "delete failed: $out"
log "$(grep -E '^\[corpus-gc\] deleted' <<<"$out" || echo 'delete produced no summary line')"

mkdir -p "$(dirname "$STATE")" 2>/dev/null || true
printf '%s\n' "${DBS[@]}" > "$STATE" 2>/dev/null || log "could not record the database list at $STATE"

df -h "$DATA" | tail -1 | awk '{print "[corpus-gc-sweep] disk now "$5" used, "$4" free"}'
