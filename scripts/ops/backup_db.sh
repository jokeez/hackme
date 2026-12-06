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
# Why `sqlite3 .backup` and not `cp`: this runs against a live chain. `cp` of a
# database being written to can capture a torn page, and the result looks like a
# backup right up to the day you need it. The backup API takes a read lock and
# produces a file SQLite itself considers consistent; each snapshot is then
# quick_check'ed before it goes into the archive. `cp` of db+wal+shm stays as the
# fallback for a host without the sqlite3 CLI.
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

free_mb="$(df -Pm "$BACKUP_DIR" | awk 'NR==2 {print $4}')"
if [[ -n "$free_mb" ]] && (( free_mb < MIN_FREE_MB )); then
  log "ABORT: only ${free_mb} MB free in $BACKUP_DIR, need ${MIN_FREE_MB} MB" >&2
  log "       Prune old archives or lower KEEP rather than letting a backup fill the disk" >&2
  exit 3
fi

tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT

have_sqlite=0
command -v sqlite3 >/dev/null 2>&1 && have_sqlite=1

copied=0
skipped=()
{
  echo "created_at_utc=$STAMP"
  echo "host=$(hostname)"
  echo "method=$([[ $have_sqlite == 1 ]] && echo 'sqlite3 .backup + quick_check' || echo 'cp db+wal+shm')"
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
  if (( have_sqlite )); then
    if ! sqlite3 "file:$db?mode=ro" ".backup '$tmp_dir/$name'" 2>>"$tmp_dir/errors.txt"; then
      log "WARN: .backup failed for $name, falling back to cp" >&2
      cp -f "$db" "$tmp_dir/$name"
      [[ -f "$db-wal" ]] && cp -f "$db-wal" "$tmp_dir/$name-wal"
      [[ -f "$db-shm" ]] && cp -f "$db-shm" "$tmp_dir/$name-shm"
    else
      check="$(sqlite3 "$tmp_dir/$name" 'PRAGMA quick_check;' 2>&1 | head -1)"
      if [[ "$check" != "ok" ]]; then
        log "ABORT: snapshot of $name failed quick_check: $check" >&2
        exit 4
      fi
      echo "quick_check_$name=ok" >>"$tmp_dir/METADATA.txt"
    fi
  else
    cp -f "$db" "$tmp_dir/$name"
    [[ -f "$db-wal" ]] && cp -f "$db-wal" "$tmp_dir/$name-wal"
    [[ -f "$db-shm" ]] && cp -f "$db-shm" "$tmp_dir/$name-shm"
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
