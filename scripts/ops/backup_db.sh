#!/usr/bin/env bash
# Snapshot the node's SQLite databases into one dated tar.gz, with retention.
#
#   bash scripts/ops/backup_db.sh
#   DB_PATHS="/opt/hackme/data/hackme.db /opt/hackme/data/coordinator_fuzz.db" \
#     BACKUP_DIR=/opt/hackme/backups KEEP=5 bash scripts/ops/backup_db.sh
#
# Env:
#   DB_PATHS     space-separated databases to include (default: DB_PATH, default
#                $ROOT/data/hackme.db). A path that does not exist is skipped with a
#                note; the run only fails if NOTHING could be backed up.
#   DB_PATH      single-database form, kept for older callers
#   BACKUP_DIR   default $ROOT/backups
#   KEEP         how many archives to keep (default 7, 0 = keep everything)
#   MIN_FREE_MB  refuse to start below this much free space in BACKUP_DIR (default 3000)
#
# Why `VACUUM INTO` and not `cp` or `sqlite3 .backup`: this runs against live
# WAL databases. `cp` of a database being written to can capture a torn page or
# miss the WAL. The shell `.backup` command copies 100 pages at a time and
# restarts whenever another connection writes, so a busy coordinator database
# can rewrite the snapshot forever without finishing. `VACUUM INTO` reads one
# consistent snapshot and writes a compacted copy. Each snapshot is then
# quick_check'ed before it goes into the archive.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DB_PATH="${DB_PATH:-$ROOT_DIR/data/hackme.db}"
DB_PATHS="${DB_PATHS:-$DB_PATH}"
BACKUP_DIR="${BACKUP_DIR:-$ROOT_DIR/backups}"
KEEP="${KEEP:-7}"
MIN_FREE_MB="${MIN_FREE_MB:-3000}"
STAMP="$(date -u +"%Y%m%dT%H%M%SZ")"
OUT="$BACKUP_DIR/hackme-db-$STAMP.tar.gz"

log() { echo "[backup-db] $*"; }

mkdir -p "$BACKUP_DIR"
case "$BACKUP_DIR$DB_PATHS" in
  *\'*)
    log "ABORT: backup paths must not contain a single quote" >&2
    exit 3
    ;;
esac

free_mb="$(df -Pm "$BACKUP_DIR" | awk 'NR==2 {print $4}')"
need_mb=0
for db in $DB_PATHS; do
  if [[ -f "$db" && -s "$db" ]]; then
    sz="$(du -Pm "$db" | awk '{print $1}')"
    need_mb=$((need_mb + sz + 1))
  fi
done
# Snapshots and the archive share this filesystem. Keep MIN_FREE_MB after the
# uncompressed copies, because the archive is written while those copies exist.
if [[ -n "$free_mb" ]] && (( free_mb < need_mb + MIN_FREE_MB )); then
  log "ABORT: only ${free_mb} MB free in $BACKUP_DIR, snapshots need about ${need_mb} MB plus ${MIN_FREE_MB} MB reserve" >&2
  log "       Prune old archives or leftover database copies rather than letting a backup fill the disk" >&2
  exit 3
fi

tmp_dir="$(mktemp -d "$BACKUP_DIR/.incomplete.XXXXXX")"
trap 'rm -rf "$tmp_dir"' EXIT

have_sqlite=0
command -v sqlite3 >/dev/null 2>&1 && have_sqlite=1

copied=0
skipped=()
{
  echo "created_at_utc=$STAMP"
  echo "host=$(hostname)"
  echo "method=$([[ $have_sqlite == 1 ]] && echo 'sqlite3 VACUUM INTO + quick_check' || echo 'missing sqlite3')"
} >"$tmp_dir/METADATA.txt"

for db in $DB_PATHS; do
  name="$(basename "$db")"
  if [[ ! -f "$db" ]]; then
    skipped+=("$name (missing)")
    continue
  fi
  if [[ ! -s "$db" ]]; then
    skipped+=("$name (empty)")
    continue
  fi
  log "snapshot start $name ($(du -h "$db" | cut -f1))"
  if (( have_sqlite )); then
    rm -f "$tmp_dir/$name"
    if ! sqlite3 -cmd ".timeout 60000" "$db" "VACUUM INTO '$tmp_dir/$name';" 2>>"$tmp_dir/errors.txt"; then
      log "ABORT: VACUUM INTO failed for $name" >&2
      if [[ -s "$tmp_dir/errors.txt" ]]; then
        log "       $(tr '\n' ' ' <"$tmp_dir/errors.txt")" >&2
      fi
      exit 4
    fi
    check="$(sqlite3 "$tmp_dir/$name" 'PRAGMA quick_check;' 2>&1 | head -1)"
    if [[ "$check" != "ok" ]]; then
      log "ABORT: snapshot of $name failed quick_check: $check" >&2
      exit 4
    fi
    echo "quick_check_$name=ok" >>"$tmp_dir/METADATA.txt"
  else
    log "ABORT: sqlite3 is required for a consistent live snapshot" >&2
    exit 4
  fi
  echo "db=$db" >>"$tmp_dir/METADATA.txt"
  copied=$((copied + 1))
  log "snapshot $name ($(du -h "$tmp_dir/$name" | cut -f1))"
done

if (( copied == 0 )); then
  log "ABORT: nothing to back up — none of DB_PATHS exists: $DB_PATHS" >&2
  exit 1
fi
if (( ${#skipped[@]} )); then
  log "skipped: ${skipped[*]}"
fi

tar -C "$tmp_dir" -czf "$OUT" .
log "created $OUT ($(du -h "$OUT" | cut -f1), $copied database(s))"

# Retention last: a failed snapshot must never delete a good archive.
if (( KEEP > 0 )); then
  mapfile -t old < <(ls -1t "$BACKUP_DIR"/hackme-db-*.tar.gz 2>/dev/null | tail -n +$((KEEP + 1)) || true)
  for f in "${old[@]}"; do
    [[ -n "$f" ]] || continue
    log "prune $(basename "$f")"
    rm -f "$f"
  done
fi
