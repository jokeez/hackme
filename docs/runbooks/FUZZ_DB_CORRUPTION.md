# Runbook: `coordinator_fuzz.db` corruption / the fuzz lane stops dispatching

**First seen 2026-12-03.** The pool's fuzz lane was down for roughly nine hours and
nothing alarmed. PoH mining kept producing blocks the whole time, every HTTP health
check stayed green, and the service reported itself healthy.

## What it looks like

| signal | value during the incident |
|---|---|
| `GET /pool/coordinator/api/fuzz/pool/stats` | `work_pending: 0` while `campaigns_running: 1` |
| a running campaign | stuck at 0 of 1200 runs, `runs_paid_units = 0` |
| `drop_reason_count.no_fuzz_work` | frozen (workers ask, get nothing) |
| `coordinator_fuzz.db` mtime | frozen for hours |
| `SELECT ... FROM fuzz_work_items` | `database disk image is malformed (11)` |
| `PRAGMA quick_check` | `btreeInitPage() returns error code 11` on the table and its indexes |

A tell worth remembering: a corrupt index can answer *some* queries with values from
the wrong column. `SELECT status, COUNT(*) ... GROUP BY status` returned campaign ids
in the status column. Any query shaped like that against a table that will not
full-scan means index damage, not a logic bug.

The money side is a separate database. Check it before anything else, and expect it
to be clean:

```
sqlite3 -readonly "file:/opt/hackme/data/hackme.db?mode=ro" "PRAGMA quick_check(20);"
```

In this incident `hackme.db` returned `ok` and was being written normally. PoH state
lives in `coordinator.db`, also separate and also fine. Only `coordinator_fuzz.db`
was damaged.

## Why the obvious repairs do not work

- `.recover` needs `sqlite_dbpage`; the sqlite3 build on the hub (3.45.1) does not
  have it and fails with `no such table: sqlite_dbpage`.
- `DROP TABLE fuzz_work_items` fails too — dropping walks the same corrupt b-tree.
- `VACUUM` / `VACUUM INTO` read every page, so they fail for the same reason.

## The repair

Work items are ephemeral scheduling state: shards the coordinator hands out. Campaigns,
escrow, findings, corpus and harnesses live in other tables and survive. So rebuild the
database around the damage instead of trying to repair it.

Build the replacement **before** stopping anything — the coordinator serves PoH work too,
and stopping it idles every miner. Downtime is then seconds, not minutes.

```bash
SRC=/opt/hackme/data/coordinator_fuzz.db
cd /tmp

# 1. schema, then every table except the corrupt one
sudo sqlite3 -readonly "file:$SRC?mode=ro" \
  'select sql||";" from sqlite_master where sql is not null and type in ("table","index","trigger","view");' > schema.sql
sqlite3 cfr.db < schema.sql   # sqlite_sequence/sqlite_stat1 parse errors here are expected
sudo sqlite3 -readonly "file:$SRC?mode=ro" \
  'select name from sqlite_master where type="table" and name not like "sqlite_%" and name<>"fuzz_work_items";' > tables.txt
{
  echo 'PRAGMA journal_mode=OFF; PRAGMA synchronous=OFF;'
  echo "ATTACH \"$SRC\" AS src;"
  while read -r t; do [ -n "$t" ] && echo "INSERT INTO main.$t SELECT * FROM src.$t;"; done < tables.txt
} > copy.sql
sudo sqlite3 cfr.db < copy.sql
```

**Then seed the work-item sequence past all history.** This step is not optional:

```bash
# take the real value from the damaged db first
sudo sqlite3 -readonly "file:$SRC?mode=ro" 'select seq from sqlite_sequence where name="fuzz_work_items";'
sudo sqlite3 cfr.db 'INSERT INTO sqlite_sequence(name,seq) VALUES("fuzz_work_items",<that value>);'
```

`fuzz_settle_outbox` has a UNIQUE index on
`(campaign_id, kind, miner_address, severity, work_item_id)` used for payout dedup —
"same tuple returns the existing row id". If work-item ids restart at 1, a genuine
payout can be silently folded into a stale outbox row and never paid. Seeding the
sequence removes that class of bug entirely.

Verify before swapping — integrity, every row count, and the sequences:

```bash
sqlite3 -readonly "file:/tmp/cfr.db?mode=ro" 'PRAGMA integrity_check(20);'   # must be: ok
# compare counts for each table in tables.txt, src vs new
diff <(sudo sqlite3 -readonly "file:$SRC?mode=ro" 'select name,seq from sqlite_sequence order by name;') \
     <(sqlite3 -readonly "file:/tmp/cfr.db?mode=ro" 'select name,seq from sqlite_sequence order by name;')
```

Swap, keeping the damaged file:

```bash
STAMP=$(date -u +%Y%m%dT%H%M%SZ)
sudo systemctl stop hackme-coordinator
stat -c %y "$SRC"                      # confirm mtime did not move during the rebuild
sudo mv "$SRC" "${SRC}.corrupt-${STAMP}"
sudo mv "${SRC}-wal" "${SRC}.corrupt-${STAMP}-wal" 2>/dev/null || true
sudo mv "${SRC}-shm" "${SRC}.corrupt-${STAMP}-shm" 2>/dev/null || true
sudo cp /tmp/cfr.db "$SRC"
sudo chown hackme:hackme "$SRC"; sudo chmod 644 "$SRC"
sudo systemctl start hackme-coordinator
```

## Confirming it actually worked

Dispatch resuming is not the same as the lane working. Check all of it:

```bash
bash /opt/hackme/scripts/ops/fuzz_lane_watch.sh          # pending|leased|total
sudo sqlite3 -readonly "file:$SRC?mode=ro" \
  'select status, count(*), max(attempts) from fuzz_work_items group by status;'
sudo sqlite3 -readonly "file:$SRC?mode=ro" \
  'select last_error, count(*) from fuzz_work_items where last_error<>"" group by last_error;'
```

Healthy: shards appear and `pending` falls, `leased` is spread over many distinct
`lease_owner`s, `done` starts climbing, `attempts` stays low and `last_error` is empty.
On 2026-12-04 the lane went from `0 pending` to the full 1200 budget sharded, 123 leased
across 37 workers, first completion within minutes, and no errors on any row.

**What is lost:** the `fuzz_work_items` history — on 2026-12-04 that was 222,483 `done`
and 382,837 `cancelled` rows of past scheduling. Nothing references them; `work_done` in
the public stats restarts from zero. The file also shrank 2.4 GB → 549 MB, which is how
much of it was that history.

## Prevention

`scripts/ops/fuzz_lane_watch.sh` runs hourly via `hackme-fuzz-lane.timer` and fails on
any of: the integrity check not returning `ok`, `fuzz_work_items` refusing a full scan,
or a campaign running past the grace window with nothing pending and nothing leased.
The third is the one that catches a stall whose cause is not corruption.

Install (units in `scripts/ops/systemd/`):

```bash
sudo install -o hackme -g hackme -m 755 scripts/ops/fuzz_lane_watch.sh /opt/hackme/scripts/ops/
sudo install -m 644 scripts/ops/systemd/hackme-fuzz-lane.{service,timer} /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now hackme-fuzz-lane.timer
```
