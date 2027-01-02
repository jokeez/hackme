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
#   JSON_PATHS   space-separated JSON state files to include (default: none). Each
#                copy must parse. Missing and empty files are skipped. An invalid
#                file is left out, the archive is still published without pruning,
#                and the run exits 5. Seeds, tokens and keys are refused.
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
# quick_check'ed before it goes into the archive. Snapshots are streamed into
# the archive one at a time, largest first, so peak disk use is about the
# largest snapshot. The archive only gets its final name once it is complete.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DB_PATH="${DB_PATH:-$ROOT_DIR/data/hackme.db}"
DB_PATHS="${DB_PATHS:-$DB_PATH}"
JSON_PATHS="${JSON_PATHS:-}"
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

# Allowlist by name only, and refuse anything that looks like key material.
declare -A json_seen=()
for jf in $JSON_PATHS; do
  jbase="$(basename "$jf")"
  if [[ -n "${json_seen[$jbase]:-}" ]]; then
    log "ABORT: duplicate JSON state name $jbase" >&2
    exit 3
  fi
  json_seen[$jbase]=1
  lname="$(basename "$jf" | tr '[:upper:]' '[:lower:]')"
  if [[ "$lname" != *.json || "$jf" == */.secrets/* || "$lname" =~ (seed|token|secret|key|passw|mnemonic|wallet|cred) ]]; then
    log "ABORT: refusing to back up $lname as JSON state" >&2
    exit 3
  fi
done

free_mb_now() { df -Pm "$BACKUP_DIR" | awk 'NR==2 {print $4}'; }

# Estimated size of the VACUUM INTO copy in MB: the file minus its free pages,
# read from the SQLite header so the estimate never opens the live database.
snapshot_mb() {
  local db="$1" sz page free
  sz="$(du -Pm "$db" | awk '{print $1}')"
  page="$(od -An -tu2 --endian=big -j16 -N2 "$db" 2>/dev/null | tr -d ' ' || true)"
  free="$(od -An -tu4 --endian=big -j36 -N4 "$db" 2>/dev/null | tr -d ' ' || true)"
  [[ "$page" == "1" ]] && page=65536
  if [[ "$page" =~ ^[0-9]+$ && "$free" =~ ^[0-9]+$ ]] && (( page >= 512 )); then
    sz=$((sz - page * free / 1048576))
    (( sz < 0 )) && sz=0
  fi
  if [[ -s "$db-wal" ]]; then
    sz=$((sz + $(du -Pm "$db-wal" | awk '{print $1}')))
  fi
  echo $((sz + 1))
}

free_mb="$(free_mb_now)"
total_mb=0
largest_mb=0
largest_db=""
for db in $DB_PATHS; do
  if [[ -f "$db" && -s "$db" ]]; then
    sz="$(snapshot_mb "$db")"
    total_mb=$((total_mb + sz))
    if (( sz > largest_mb )); then
      largest_mb=$sz
      largest_db="$db"
    fi
  fi
done

# The largest database is snapshotted first, while the archive is still empty,
# so the peak is that one snapshot. MIN_FREE_MB covers the archive written after
# it, and the writer stops if free space drops below half of that reserve.
need_mb=$largest_mb
order="$largest_db"
for db in $DB_PATHS; do
  [[ "$db" == "$largest_db" ]] || order="$order $db"
done

if [[ -n "$free_mb" ]] && (( free_mb < need_mb + MIN_FREE_MB )); then
  log "ABORT: only ${free_mb} MB free in $BACKUP_DIR, snapshots need about ${need_mb} MB plus ${MIN_FREE_MB} MB reserve" >&2
  log "       Prune old archives or leftover database copies rather than letting a backup fill the disk" >&2
  exit 3
fi

if ! command -v python3 >/dev/null 2>&1; then
  log "ABORT: python3 is required to stream snapshots into the archive" >&2
  exit 4
fi

tmp_dir="$(mktemp -d "$BACKUP_DIR/.incomplete.XXXXXX")"
writer_pid=""
cleanup() {
  if [[ -n "$writer_pid" ]]; then
    kill "$writer_pid" 2>/dev/null || true
    wait "$writer_pid" 2>/dev/null || true
  fi
  rm -rf "$tmp_dir"
}
trap cleanup EXIT
trap 'exit 143' TERM INT
trap '' PIPE

# Stream each checked snapshot into the archive and drop it right away. Holding
# every uncompressed copy until the end needed more free space than the hub had
# from 2026-12-27 on, and no backup was taken for a week.
PART="$tmp_dir/archive.part"
coproc ARCHIVER {
  exec python3 -I -c '
import os, shutil, sys, tarfile
out, root, floor = sys.argv[1], sys.argv[2], int(sys.argv[3]) << 20

class Guard:
    # The preflight archive size is an estimate, so enforce a floor while writing.
    def __init__(self, f):
        self.f, self.n = f, 0
    def read(self, size):
        self.n += size
        if self.n >= 64 << 20:
            self.n = 0
            if shutil.disk_usage(root).free < floor:
                sys.exit("free space fell below the reserve while writing the archive")
        return self.f.read(size)

done = False
with tarfile.open(out, "w:gz", compresslevel=6, format=tarfile.GNU_FORMAT) as tar:
    tar.add(root, arcname=".", recursive=False)
    for line in sys.stdin:
        name = line.rstrip("\n")
        if name == "/":
            done = True
            break
        info = tar.gettarinfo(root + "/" + name, arcname="./" + name)
        with open(root + "/" + name, "rb") as f:
            tar.addfile(info, Guard(f))
        print("ok", flush=True)
sys.exit(0 if done else 1)
' "$PART" "$tmp_dir" "$((MIN_FREE_MB / 2))"
}
writer_pid="$ARCHIVER_PID"
exec {arch_in}>&"${ARCHIVER[1]}" {arch_out}<&"${ARCHIVER[0]}"

archive_add() {
  local ack=""
  if ! printf '%s\n' "$1" >&"$arch_in" || ! read -r ack <&"$arch_out" || [[ "$ack" != "ok" ]]; then
    log "ABORT: writing $1 to the archive failed" >&2
    exit 4
  fi
  rm -f "${tmp_dir:?}/$1"
}

have_sqlite=0
command -v sqlite3 >/dev/null 2>&1 && have_sqlite=1

copied=0
skipped=()
{
  echo "created_at_utc=$STAMP"
  echo "host=$(hostname)"
  echo "method=$([[ $have_sqlite == 1 ]] && echo 'sqlite3 VACUUM INTO + quick_check' || echo 'missing sqlite3')"
} >"$tmp_dir/METADATA.txt"

for db in $order; do
  name="$(basename "$db")"
  if [[ ! -f "$db" ]]; then
    skipped+=("$name (missing)")
    continue
  fi
  if [[ ! -s "$db" ]]; then
    skipped+=("$name (empty)")
    continue
  fi
  free_mb="$(free_mb_now)"
  if [[ -n "$free_mb" ]] && (( free_mb < $(snapshot_mb "$db") + MIN_FREE_MB / 2 )); then
    log "ABORT: only ${free_mb} MB free in $BACKUP_DIR before snapshotting $name" >&2
    exit 3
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
  archive_add "$name"
done

if (( copied == 0 )); then
  log "ABORT: nothing to back up — none of DB_PATHS exists: $DB_PATHS" >&2
  exit 1
fi
if (( ${#skipped[@]} )); then
  log "skipped: ${skipped[*]}"
fi

# The SQLite ledger is authoritative and the settler re-exports this JSON from
# it on start. The settler holds its flock for most of the day, so these copies
# are taken right after the snapshots without waiting for that lock.
capture_json() {
  python3 -I -c '
import json, os, stat, sys, time, re
src, dst = sys.argv[1], sys.argv[2]
limit = 64 << 20
bad = re.compile(r"^(.*_)?(seed|seed_hex|token|secret|password|passwd|mnemonic|private_key|privkey|api_key|secret_key)$", re.I)

def obj(pairs):
    d = {}
    for k, v in pairs:
        if k in d:
            raise ValueError("duplicate key")
        if bad.match(k) and v not in (None, "", [], {}):
            sys.exit(5)
        d[k] = v
    return d

def const(c):
    raise ValueError(c)

for attempt in range(5):
    fd = os.open(src, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    st = os.fstat(fd)
    if not stat.S_ISREG(st.st_mode):
        sys.exit(4)
    with os.fdopen(fd, "rb") as f:
        raw = f.read(limit + 1)
    if len(raw) > limit:
        sys.exit(4)
    try:
        json.loads(raw.decode("utf-8"), object_pairs_hook=obj, parse_constant=const)
        break
    except (ValueError, RecursionError):
        time.sleep(1)
else:
    sys.exit(6 if not raw else 4)
with open(os.open(dst, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "wb") as f:
    f.write(raw)
' "$1" "$2" 2>/dev/null
}

json_copied=0
json_failed=0
for jf in $JSON_PATHS; do
  name="$(basename "$jf")"
  if [[ ! -e "$jf" && ! -L "$jf" ]]; then
    log "skipped: $name (missing)"
    continue
  fi
  rc=0
  capture_json "$jf" "$tmp_dir/$name" || rc=$?
  if (( rc == 6 )); then
    log "skipped: $name (empty)"
    continue
  elif (( rc != 0 )); then
    rm -f "${tmp_dir:?}/$name"
    if (( rc == 5 )); then
      log "ERROR: $name left out: it contains a field that looks like a secret" >&2
    else
      log "ERROR: $name left out: not a readable, valid JSON file" >&2
    fi
    echo "json_failed=$jf" >>"$tmp_dir/METADATA.txt"
    json_failed=$((json_failed + 1))
    continue
  fi
  echo "json=$jf" >>"$tmp_dir/METADATA.txt"
  json_copied=$((json_copied + 1))
  log "json $name (valid)"
  archive_add "$name"
done

archive_add METADATA.txt
printf '/\n' >&"$arch_in" || true
if ! wait "$writer_pid"; then
  writer_pid=""
  log "ABORT: finishing the archive failed" >&2
  exit 4
fi
writer_pid=""
if ! gzip -t "$PART"; then
  log "ABORT: archive failed gzip -t" >&2
  exit 4
fi
chmod 600 "$PART"
mv "$PART" "$OUT"
log "created $OUT ($(du -h "$OUT" | cut -f1), $copied database(s), $json_copied json file(s))"

if (( json_failed > 0 )); then
  log "ERROR: $json_failed JSON state file(s) missing from this archive; keeping older archives" >&2
  exit 5
fi

# Retention last: a failed snapshot must never delete a good archive.
if (( KEEP > 0 )); then
  mapfile -t old < <(ls -1t "$BACKUP_DIR"/hackme-db-*.tar.gz 2>/dev/null | tail -n +$((KEEP + 1)) || true)
  for f in "${old[@]}"; do
    [[ -n "$f" ]] || continue
    log "prune $(basename "$f")"
    rm -f "$f"
  done
fi
