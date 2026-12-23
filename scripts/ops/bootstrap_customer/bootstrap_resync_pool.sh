#!/usr/bin/env bash
# Push bootstrap node pool campaigns to production coordinator.
set -euo pipefail

# shellcheck source=../lib/curl_secret.sh
source "$(cd "$(dirname "$0")/.." && pwd)/lib/curl_secret.sh"
INSTALL="${BOOTSTRAP_INSTALL:-/opt/hackme-bootstrap}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
COORD="${HACKME_POOL_COORDINATOR_URL:-https://hackme.tech/pool/coordinator}"
COORD="${COORD%/}"
# shellcheck source=load_coord_token.sh
source "$(dirname "$0")/load_coord_token.sh"
load_bootstrap_coord_token
COORD_ADMIN="${COORD_POLL_TOKEN:-}"
DB="${HACKME_DATA_DIR:-$INSTALL/data}/hackme.db"
CID_FILTER="${CAMPAIGN_ID:-}"
[[ -n "$COORD_ADMIN" ]] || { echo "[bootstrap-resync] missing coordinator admin token" >&2; exit 1; }
[[ -f "$DB" ]] || { echo "[bootstrap-resync] missing db $DB" >&2; exit 1; }

python3 - "$DB" "$CID_FILTER" <<'PY' | while read -r body; do
import json, sqlite3, sys
db, filt = sys.argv[1], sys.argv[2].strip()
con = sqlite3.connect(db)
cur = con.execute(
    """SELECT id, campaign_type, title, description, status, budget_runs, budget_seconds, config_json, COALESCE(owner_ref,'')
       FROM fuzz_campaigns
       WHERE json_extract(config_json, '$.pool_distributed') IN (1, 'true', '1')
         AND status IN ('planned', 'running')
       ORDER BY created_at DESC"""
)
for row in cur:
    cid = row[0]
    if filt and cid != filt:
        continue
    cfg = json.loads(row[7] or "{}")
    # A v2 open is registered by hub dispatch after inclusion. Resync of a thin
    # mirror row (no budget, Hunt fields stripped) used to win that race, run as
    # unpaid Dig, and leave the Hunt escrow locked.
    try:
        budget = float(cfg.get("budget_hmc") or 0)
    except (TypeError, ValueError):
        budget = 0.0
    if budget <= 0:
        print(f"[bootstrap-resync] skip {cid}: budget_hmc missing", file=sys.stderr)
        continue
    ctype = (row[1] or "").strip().lower()
    if ctype == "hunt":
        hunt_pkg = str(cfg.get("hunt_package") or "").strip()
        work_kind = str(cfg.get("work_kind") or "").strip()
        if not hunt_pkg and work_kind != "hunt_shard":
            print(f"[bootstrap-resync] skip {cid}: hunt config is not sealed", file=sys.stderr)
            continue
    cfg["pool_distributed"] = True
    owner = (row[8] or "").strip()
    body = {
        "id": row[0],
        "campaign_type": row[1] or "property",
        "title": row[2] or row[0],
        "description": row[3] or "",
        "owner_ref": owner,
        "status": "running",
        "budget_runs": row[5],
        "budget_seconds": row[6],
        "config": cfg,
    }
    print(json.dumps(body, separators=(",", ":")))
con.close()
PY
  cid="$(jq -r '.id' <<<"$body")"
  echo "[bootstrap-resync] POST $cid"
  # Bound wait: coordinator campaign create can stall; never hang the Dig place bot.
  code="$(hackme_curl_token "X-Hackme-Admin-Token" "$COORD_ADMIN" -sS --connect-timeout 10 --max-time "${RESYNC_CURL_MAX_TIME:-45}" \
 -o /tmp/bootstrap-resync-out.json -w '%{http_code}' -X POST "$COORD/api/fuzz/pool/campaigns" \
 -H "Content-Type: application/json" \
 -d "$body" || true)"
  if [[ "$code" != "200" ]]; then
    echo "[bootstrap-resync] FAIL HTTP $code: $(head -c 500 /tmp/bootstrap-resync-out.json 2>/dev/null)" >&2
    exit 1
  fi
  jq -c '{ok,campaign_id,pool_distributed,work_queue,error,reason}' /tmp/bootstrap-resync-out.json 2>/dev/null || cat /tmp/bootstrap-resync-out.json
  if [[ "$(jq -r '.ok // false' /tmp/bootstrap-resync-out.json 2>/dev/null)" != "true" ]]; then
    echo "[bootstrap-resync] FAIL body ok!=true" >&2
    exit 1
  fi
done
