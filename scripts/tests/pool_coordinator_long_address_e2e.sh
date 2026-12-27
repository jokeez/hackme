#!/usr/bin/env bash
# Live pool coordinator→campaign E2E with a long Owner-Ref.
# Funds the distinct long on-chain account, confirms with the long form,
# waits for coordinator pickup, cancels, and checks the prepaid refund.
# A prefix-only long Owner-Ref must be refused. Short and long chain balances
# stay separate. Secrets are never printed.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="${OUT:-/tmp/hackme-pool-long-e2e-$STAMP}"
mkdir -p "$OUT" && chmod 700 "$OUT"
HUB="${HACKME_ORDERS_HUB_URL:-https://hackme.tech}"
BASE="${HACKME_CHAIN_BASE:-https://hackme.tech}"
PUB_FILE="${HACKME_ORDERS_PUBLISH_TOKEN_FILE:-$ROOT/.secrets/hackme_coordinator_orders_publish_token}"
TREASURY_SEED="${TREASURY_FUND_SEED_HEX:-$ROOT/.secrets/hackme_treasury_ed25519_seed.hex}"
TREASURY=HMC-719006d93916ad52
DEVFEE=HMC-719006d93916ad52
FUND_HMC="${FUND_HMC:-15}"
BUDGET_HMC="${BUDGET_HMC:-1}"
WAIT_RUNS_SEC="${WAIT_RUNS_SEC:-240}"

log() { echo "[pool-long-e2e $(date -u +%H:%M:%S)] $*" | tee -a "$OUT/run.log"; }
die() { log "FAIL: $*"; printf '{"ok":false,"error":%s}\n' "$(printf '%s' "$*" | python3 -c 'import json,sys; print(json.dumps(sys.stdin.read()))')" >"$OUT/VERDICT.json"; exit 1; }

# Default targets are the live hub and a treasury spend. Isolated local coverage
# lives in orders_pool_coordinator_long_address_e2e_test.go. A live run needs an
# explicit operator opt-in.
case "$HUB $BASE" in
  *hackme.tech*|*127.0.0.1:18080*|*127.0.0.1:28080*)
    if [[ "${HACKME_ALLOW_LIVE_POOL_LONG_E2E:-}" != "1" ]]; then
      die "refusing live hub/treasury long-address E2E"
    fi
    ;;
esac

[[ -r "$PUB_FILE" ]] || die "publish token file missing"
[[ -r "$TREASURY_SEED" ]] || die "treasury seed missing"
unset ALLOW_SOFT_PICKUP || true

go build -o "$OUT/show_node_addr" ./tools/show_node_addr
go build -o "$OUT/sendtransfer" ./cmd/sendtransfer
go build -o "$OUT/rc20_pool_client" ./tools/rc20_pool_client

CUST="$OUT/customer"
mkdir -p "$CUST" && chmod 700 "$CUST"
python3 - <<PY
import os, secrets
p="$CUST/node_ed25519.seed"
open(p,"w").write(secrets.token_hex(32))
os.chmod(p, 0o600)
PY
mapfile -t ADDRS < <("$OUT/show_node_addr" -long "$CUST")
SHORT="${ADDRS[0]}"
LONG="${ADDRS[1]}"
[[ "$SHORT" =~ ^HMC-[0-9a-f]{16}$ ]] || die "short address missing"
[[ "$LONG" =~ ^HMC-[0-9a-f]{64}$ ]] || die "long address missing"
[[ "$LONG" != "$SHORT" ]] || die "long address collapsed to short"
log "customer_short=$SHORT"
log "customer_long=$LONG"
printf '%s\n' "$SHORT" >"$OUT/customer_short.txt"
printf '%s\n' "$LONG" >"$OUT/customer_long.txt"

addr_units() {
  curl -fsS --max-time 20 "$BASE/api/address/$1" | python3 -c 'import json,sys; print(int(json.load(sys.stdin).get("balance_units") or 0))'
}

TMP_T=$(mktemp -d) && chmod 700 "$TMP_T"
cleanup() { rm -rf "$TMP_T"; }
trap cleanup EXIT
tr -d '\r\n' <"$TREASURY_SEED" >"$TMP_T/node_ed25519.seed"
chmod 600 "$TMP_T/node_ed25519.seed"
FROM="$("$OUT/show_node_addr" "$TMP_T")"
[[ "$FROM" == "$TREASURY" ]] || die "treasury addr mismatch"

SHORT_BEFORE=$(addr_units "$SHORT")
LONG_BEFORE=$(addr_units "$LONG")
log "before short_units=$SHORT_BEFORE long_units=$LONG_BEFORE"

TOPUP=$(python3 -c "print($FUND_HMC + 0.02)")
log "treasury topup long account $TOPUP HMC"
HACKME_DATA_DIR="$TMP_T" "$OUT/sendtransfer" -base "$BASE" -to "$LONG" -amount-hmc "$TOPUP" -memo "pool_long_e2e_topup" \
  >"$OUT/topup.raw" 2>"$OUT/topup.err" || die "topup failed"
python3 -c 'import pathlib,re; t=pathlib.Path("'"$OUT/topup.raw"'").read_text(); m=re.search(r"\{.*\}",t,re.S); pathlib.Path("'"$OUT/topup.json"'").write_text(m.group(0)+"\n")' \
  || die "topup output not JSON"
TOP_TX=$(python3 -c 'import json; print(json.load(open("'"$OUT/topup.json"'")).get("tx_hash",""))')
[[ -n "$TOP_TX" ]] || die "topup missing tx_hash"
TOP_OK=0
for i in $(seq 1 90); do
  st=$(curl -fsS --max-time 20 "$BASE/api/tx/$TOP_TX" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("status",""))' 2>/dev/null || true)
  log "topup status=$st"
  if [[ "$st" == "included" || "$st" == "applied" || "$st" == "confirmed" ]]; then TOP_OK=1; break; fi
  if [[ "$st" == "rejected" || "$st" == "failed" ]]; then die "topup $st"; fi
  sleep 3
done
[[ "$TOP_OK" == "1" ]] || die "topup not included"

SHORT_AFTER_TOPUP=$(addr_units "$SHORT")
LONG_AFTER_TOPUP=$(addr_units "$LONG")
log "after topup short_units=$SHORT_AFTER_TOPUP long_units=$LONG_AFTER_TOPUP"
[[ "$SHORT_AFTER_TOPUP" == "$SHORT_BEFORE" ]] || die "long topup changed the short account balance"
[[ "$LONG_AFTER_TOPUP" -gt "$LONG_BEFORE" ]] || die "long account was not credited"

MEMO="orders_fund_v1:${LONG}"
log "customer fund DevFee from long account $FUND_HMC"
HACKME_DATA_DIR="$CUST" "$OUT/sendtransfer" -from-long -base "$BASE" -to "$DEVFEE" -amount-hmc "$FUND_HMC" -memo "$MEMO" \
  >"$OUT/fund.raw" 2>"$OUT/fund.err" || die "long fund failed ($(tail -c 400 "$OUT/fund.err" 2>/dev/null || true))"
python3 -c 'import pathlib,re; t=pathlib.Path("'"$OUT/fund.raw"'").read_text(); m=re.search(r"\{.*\}",t,re.S); pathlib.Path("'"$OUT/fund.json"'").write_text(m.group(0)+"\n")' \
  || die "fund output not JSON"
TX=$(python3 -c 'import json; print(json.load(open("'"$OUT/fund.json"'")).get("tx_hash",""))')
[[ -n "$TX" ]] || die "fund missing tx_hash"
FROM_SEEN=$(python3 -c 'import json; print(json.load(open("'"$OUT/fund.json"'")).get("from") or json.load(open("'"$OUT/fund.json"'")).get("from_address") or "")')
# Inclusion is authoritative; the send response may omit from.
FUND_OK=0
for i in $(seq 1 90); do
  st=$(curl -fsS --max-time 20 "$BASE/api/tx/$TX" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("status",""))' 2>/dev/null || true)
  log "fund status=$st"
  if [[ "$st" == "included" || "$st" == "applied" || "$st" == "confirmed" ]]; then FUND_OK=1; break; fi
  if [[ "$st" == "rejected" || "$st" == "failed" ]]; then die "fund $st"; fi
  sleep 3
done
[[ "$FUND_OK" == "1" ]] || die "fund not included"
TX_FROM=$(curl -fsS --max-time 20 "$BASE/api/tx/$TX" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("from_address") or d.get("from") or (d.get("tx") or {}).get("from") or "")')
log "fund from=$TX_FROM"
[[ "$TX_FROM" == "$LONG" ]] || die "fund tx from $TX_FROM want long $LONG"

export HACKME_ORDERS_HUB_URL="$HUB"
export HACKME_POOL_ORDERS_PUBLISH_TOKEN
HACKME_POOL_ORDERS_PUBLISH_TOKEN="$(tr -d '\r\n' <"$PUB_FILE")"
export HACKME_DATA_DIR="$CUST"
export HACKME_ORDERS_OWNER_FORM=long

log "hub fund confirm with long Owner-Ref"
"$OUT/rc20_pool_client" fund-confirm --tx "$TX" --amount-hmc "$FUND_HMC" >"$OUT/fund_confirm.json" 2>"$OUT/fund_confirm.err" \
  || die "fund confirm failed ($(tail -c 300 "$OUT/fund_confirm.err" 2>/dev/null || true) $(tail -c 300 "$OUT/fund_confirm.json" 2>/dev/null || true))"
PRE_BEFORE=$(python3 -c 'import json; j=json.load(open("'"$OUT/fund_confirm.json"'")); print((j.get("funded") or {}).get("spendable_after_hmc") or j.get("spendable_hmc") or "")')
log "prepaid_after_fund=$PRE_BEFORE"

# Prefix-only long Owner-Ref must not spend this prepaid.
FLIP=0
[[ "${LONG: -1}" == "0" ]] && FLIP=1
FORGED="${LONG:0:${#LONG}-1}${FLIP}"
log "forged prefix Owner-Ref must fail"
if HACKME_ORDERS_OWNER_REF="$FORGED" "$OUT/rc20_pool_client" prepaid >"$OUT/forged.json" 2>"$OUT/forged.err"; then
  die "forged long Owner-Ref was accepted"
fi
log "forged Owner-Ref refused"

log "hub dig budget=$BUDGET_HMC with long Owner-Ref"
"$OUT/rc20_pool_client" dig --budget-hmc "$BUDGET_HMC" --title "pool-long-e2e-$STAMP" \
  --campaign-id "campaign-pool-long-e2e-$STAMP" --idempotency-key "pool-long-e2e-$STAMP" >"$OUT/dig.json" 2>"$OUT/dig.err" \
  || die "dig failed ($(tail -c 500 "$OUT/dig.err" 2>/dev/null || true) $(tail -c 500 "$OUT/dig.json" 2>/dev/null || true))"
CID=$(python3 -c 'import json; j=json.load(open("'"$OUT/dig.json"'")); print(j.get("campaign_id") or (j.get("campaign") or {}).get("id") or "")')
[[ -n "$CID" ]] || die "no campaign_id"
HUB_POOL=$(python3 -c 'import json; print(json.load(open("'"$OUT/dig.json"'")).get("hub_pool"))')
log "campaign_id=$CID hub_pool=$HUB_POOL"
REPORT_TOK=$(python3 -c 'import json; print(json.load(open("'"$OUT/dig.json"'")).get("customer_report_token") or "")')

RUNS=0
DEADLINE=$((SECONDS + WAIT_RUNS_SEC))
while (( SECONDS < DEADLINE )); do
  if [[ -n "$REPORT_TOK" ]]; then
    PROG=$(curl -fsS --max-time 12 -H "X-Hackme-Report-Token: $REPORT_TOK" \
      "${HUB}/api/fuzz/campaigns/${CID}/pulse" 2>/dev/null || true)
  else
    PROG=""
  fi
  if [[ -n "$PROG" ]]; then
    printf '%s' "$PROG" >"$OUT/progress.json"
    RUNS=$(python3 - <<'PY' "$OUT/progress.json" 2>/dev/null || echo 0
import json,sys
j=json.load(open(sys.argv[1]))
def pick(o):
  if not isinstance(o,dict): return 0
  for k in ("runs_done","runs","shards_done","progress_runs"):
    if k in o:
      try: return int(o[k] or 0)
      except Exception: return 0
  return 0
n=pick(j) or pick(j.get("campaign") or {}) or pick(j.get("progress") or {}) or pick(j.get("summary") or {})
esc=j.get("escrow") or {}
if not n: n=pick(esc)
print(n)
PY
)
  fi
  log "runs_done=$RUNS"
  (( RUNS >= 1 )) && break
  sleep 5
done
REG=$(curl -fsS --max-time 15 -H "X-Hackme-Report-Token: $REPORT_TOK" \
  "${HUB}/api/fuzz/campaigns/${CID}" 2>/dev/null || true)
printf '%s' "$REG" >"$OUT/campaign.json"
# Live pool.live or runs_done proves work started. It does not prove the
# coordinator stored this customer's owner. Hub campaign owner_ref is the short
# prepaid key only after the full long Owner-Ref proof. Dispatch identity stays
# off the customer campaign response, so this operator gate reads it on the hub
# and requires the coordinator key to equal the hub outbox key for this campaign.
if ! python3 - <<'PY' "$OUT/dig.json" "$OUT/campaign.json"
import json,sys
for path in sys.argv[1:]:
    raw=open(path, encoding="utf-8", errors="replace").read()
    if "escrow_v2_dispatch_key" in raw:
        raise SystemExit(f"customer response leaked dispatch key: {path}")
PY
then
  "$OUT/rc20_pool_client" cancel --campaign-id "$CID" >"$OUT/cancel.json" 2>"$OUT/cancel.err" || true
  die "customer response leaked escrow_v2_dispatch_key"
fi
LONG_OWNER_REF=$(python3 -c 'import json; j=json.load(open("'"$OUT/dig.json"'")); c=j.get("campaign") or {}; print(c.get("owner_ref") or j.get("owner_ref") or "")')
[[ "$LONG_OWNER_REF" == "$SHORT" ]] || {
  "$OUT/rc20_pool_client" cancel --campaign-id "$CID" >"$OUT/cancel.json" 2>"$OUT/cancel.err" || true
  die "dig campaign owner_ref $LONG_OWNER_REF want short prepaid key $SHORT"
}
[[ "$CID" =~ ^[A-Za-z0-9._:-]+$ ]] || die "campaign id is not a safe identifier"
HUB_SSH="${HACKME_E2E_HUB_SSH:-hackme-vps}"
POOL_REG=""
BIND_DEADLINE=$((SECONDS + 90))
while (( SECONDS < BIND_DEADLINE )); do
  POOL_REG=$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$HUB_SSH" \
    "CID='$CID' SHORT='$SHORT' python3 -" <<'PY'
import hashlib, json, os, re, sqlite3, sys
cid = os.environ["CID"]
short = os.environ["SHORT"]
if not re.fullmatch(r"[A-Za-z0-9._:-]+", cid) or not re.fullmatch(r"HMC-[0-9a-f]{16}", short):
    sys.exit(2)
hub = sqlite3.connect("/opt/hackme/data/hackme.db")
coord = sqlite3.connect("/opt/hackme/data/coordinator_fuzz.db")
wit = sqlite3.connect("/opt/hackme-follower/data/hackme.db")
hub_row = hub.execute("SELECT owner_ref, COALESCE(config_json,'') FROM fuzz_campaigns WHERE id=?", (cid,)).fetchone()
coord_row = coord.execute("SELECT owner_ref, COALESCE(config_json,'') FROM fuzz_campaigns WHERE id=?", (cid,)).fetchone()
outbox = hub.execute("SELECT operation_id, campaign_id, dispatch_key, body_hash, status FROM local_fuzz_escrow_dispatch_outbox WHERE campaign_id=?", (cid,)).fetchone()
receipt = hub.execute("SELECT operation_id, body_hash, outcome, block_index, COUNT(*) FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted'", (cid,)).fetchone()
escrow = hub.execute("SELECT status, payer_address, debit_address FROM fuzz_campaign_escrow WHERE campaign_id=?", (cid,)).fetchone()
if not hub_row or not coord_row or not outbox or not receipt or not escrow:
    sys.exit(3)
cfg = json.loads(coord_row[1] or "{}")
dispatch = str(cfg.get("escrow_v2_dispatch_key") or "")
op = str(cfg.get("escrow_v2_operation_id") or "")
body = str(cfg.get("escrow_v2_body_hash") or "")
want = hashlib.sha256(("local_fuzz_escrow_dispatch_v1\x1f" + outbox[0] + "\x1f" + cid + "\x1f" + outbox[3]).encode()).hexdigest()
wit_receipt = wit.execute("SELECT outcome, block_index, body_hash FROM fuzz_escrow_open_receipts WHERE operation_id=?", (receipt[0],)).fetchone()
accepted_n = hub.execute("SELECT COUNT(*) FROM fuzz_escrow_open_receipts WHERE campaign_id=? AND outcome='accepted'", (cid,)).fetchone()[0]
ok = (
    hub_row[0] == short
    and coord_row[0] == short
    and str(cfg.get("owner_ref") or "") == short
    and "escrow_v2_dispatch_key" not in (hub_row[1] or "")
    and re.fullmatch(r"[0-9a-f]{64}", dispatch) is not None
    and dispatch == outbox[2] == want
    and op == outbox[0] == receipt[0]
    and body == outbox[3] == receipt[1]
    and outbox[1] == cid
    and outbox[4] == "acked"
    and receipt[2] == "accepted"
    and accepted_n == 1
    and wit_receipt == ("accepted", receipt[3], receipt[1])
    and escrow[1] == short
    and escrow[2] == "HMC-719006d93916ad52"
)
print("ok" if ok else "fail")
print(json.dumps({
    "campaign_id": cid,
    "hub_owner": hub_row[0],
    "coordinator_owner": coord_row[0],
    "dispatch_acked": outbox[4] == "acked",
    "dispatch_identity_match": dispatch == outbox[2] == want,
    "receipt_block": receipt[3],
    "payer_address": escrow[1],
    "debit_address": escrow[2],
}, separators=(",", ":")))
PY
  ) || POOL_REG=""
  BIND_LINE=$(printf '%s\n' "$POOL_REG" | head -n 1)
  [[ "$BIND_LINE" == "ok" ]] && break
  sleep 5
done
printf '%s\n' "$POOL_REG" >"$OUT/bind_remote.txt"
BIND_LINE=$(printf '%s\n' "$POOL_REG" | head -n 1)
log "pool_register_status=$BIND_LINE hub_pool=$HUB_POOL owner_ref=$LONG_OWNER_REF"
if [[ "$BIND_LINE" != "ok" ]]; then
  "$OUT/rc20_pool_client" cancel --campaign-id "$CID" >"$OUT/cancel.json" 2>"$OUT/cancel.err" || true
  die "campaign/owner/dispatch bind failed for $CID"
fi
printf '%s\n' "$POOL_REG" | tail -n 1 >"$OUT/bind.json"


log "hub cancel with long Owner-Ref"
# A 64-run Dig can complete before cancel. Terminal close is then retryable:
# the first cancel/finalize returns escrow_close_pending until the unused
# remainder is included. Long Owner-Ref must still be accepted on that retry.
for i in $(seq 1 40); do
  if ! "$OUT/rc20_pool_client" cancel --campaign-id "$CID" >"$OUT/cancel.json" 2>"$OUT/cancel.err"; then
    CODE=$(python3 -c 'import json; print(json.load(open("'"$OUT/cancel.json"'")).get("code",""))' 2>/dev/null || true)
    STATUS=$(python3 -c 'import json; print(json.load(open("'"$OUT/cancel.json"'")).get("status",""))' 2>/dev/null || true)
    if [[ "$CODE" != "escrow_close_pending" && "$STATUS" != "completed" && "$STATUS" != "cancelled" ]]; then
      die "cancel failed ($(tail -c 400 "$OUT/cancel.err" 2>/dev/null || true) $(tail -c 400 "$OUT/cancel.json" 2>/dev/null || true))"
    fi
  fi
  PRE_AFTER=$(python3 -c 'import json; print(json.load(open("'"$OUT/cancel.json"'")).get("spendable_hmc",""))')
  ESC_STATUS=$(python3 -c 'import json; print((json.load(open("'"$OUT/cancel.json"'")).get("escrow") or {}).get("status",""))')
  CAMP_STATUS=$(python3 -c 'import json; print(json.load(open("'"$OUT/cancel.json"'")).get("status",""))')
  log "prepaid_after_cancel=$PRE_AFTER escrow=$ESC_STATUS campaign=$CAMP_STATUS"
  [[ "$ESC_STATUS" == "closed" ]] && break
  sleep 3
done
[[ "$ESC_STATUS" == "closed" ]] || die "escrow still $ESC_STATUS after cancel"
PAYER=$(python3 -c 'import json; print((json.load(open("'"$OUT/cancel.json"'")).get("escrow") or {}).get("payer_address") or "")')
[[ "$PAYER" == "$SHORT" ]] || die "refund destination $PAYER want prepaid owner $SHORT"
REFUND_BIND=""
REFUND_DEADLINE=$((SECONDS + 90))
while (( SECONDS < REFUND_DEADLINE )); do
  REFUND_BIND=$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$HUB_SSH" \
    "CID='$CID' SHORT='$SHORT' python3 -" <<'PY'
import os, re, sqlite3, sys
cid = os.environ["CID"]
short = os.environ["SHORT"]
if not re.fullmatch(r"[A-Za-z0-9._:-]+", cid) or not re.fullmatch(r"HMC-[0-9a-f]{16}", short):
    sys.exit(2)
hub = sqlite3.connect("/opt/hackme/data/hackme.db")
wit = sqlite3.connect("/opt/hackme-follower/data/hackme.db")
row = hub.execute("SELECT status, payer_address, debit_address FROM fuzz_campaign_escrow WHERE campaign_id=?", (cid,)).fetchone()
wit_row = wit.execute("SELECT status, payer_address, debit_address FROM fuzz_campaign_escrow WHERE campaign_id=?", (cid,)).fetchone()
ok = row == ("closed", short, "HMC-719006d93916ad52") and wit_row == row
print("ok" if ok else "fail")
PY
  ) || REFUND_BIND=""
  [[ "$REFUND_BIND" == "ok" ]] && break
  sleep 3
done
[[ "$REFUND_BIND" == "ok" ]] || die "closed escrow refund destination is not prepaid owner $SHORT on hub and witness"

# Same key, short Owner-Ref, must see the same prepaid ledger — not a second balance.
PRE_SHORT=$(HACKME_ORDERS_OWNER_FORM=short "$OUT/rc20_pool_client" prepaid | python3 -c 'import json,sys; print(json.load(sys.stdin).get("spendable_hmc",""))')
PRE_LONG_JSON=$("$OUT/rc20_pool_client" prepaid)
PRE_LONG=$(printf '%s' "$PRE_LONG_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("spendable_hmc",""))')
PRE_OWNER=$(printf '%s' "$PRE_LONG_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("owner_ref",""))')
[[ "$PRE_OWNER" == "$SHORT" ]] || die "prepaid owner_ref $PRE_OWNER want short prepaid key $SHORT"
log "prepaid short_form=$PRE_SHORT long_form=$PRE_LONG owner_ref=$PRE_OWNER"
python3 -c "import sys; a=float('$PRE_SHORT' or 0); b=float('$PRE_LONG' or 0); sys.exit(0 if abs(a-b)<1e-9 else 1)" \
  || die "short and long Owner-Ref saw different prepaid balances"

SHORT_END=$(addr_units "$SHORT")
[[ "$SHORT_END" == "$SHORT_BEFORE" ]] || die "short on-chain balance changed during long campaign path"

python3 - <<PY >"$OUT/VERDICT.json"
import json
v={
  "ok": True,
  "stamp": "$STAMP",
  "owner_short": "$SHORT",
  "owner_long": "$LONG",
  "fund_tx": "$TX",
  "campaign_id": "$CID",
  "runs_done": int("$RUNS" or 0),
  "prepaid_after_fund": "$PRE_BEFORE",
  "prepaid_after_cancel": "$PRE_AFTER",
  "escrow_status": "$ESC_STATUS",
  "pickup": int("$RUNS" or 0) >= 1,
  "owner_bound": True,
  "dispatch_bound": True,
  "refund_destination": "$PAYER",
  "path": "treasury->long account->DevFee fund->long Owner-Ref confirm->coordinator dig->cancel",
  "forged_long_refused": True,
  "short_balance_unchanged": True,
}
try:
  before=float("$PRE_BEFORE" or 0)
  after=float("$PRE_AFTER" or 0)
  budget=float("$BUDGET_HMC")
  v["refund_ok"]= after + 1e-6 >= (before - budget) and "$ESC_STATUS"=="closed"
except Exception as e:
  v["refund_ok"]=False
  v["refund_err"]=str(e)
print(json.dumps(v, indent=2))
PY
cat "$OUT/VERDICT.json"
python3 - <<PY
import importlib.util, json, pathlib, sys
v=json.load(open("$OUT/VERDICT.json"))
if not v.get("refund_ok"):
  print("FAIL: refund/escrow not closed", flush=True); sys.exit(2)
spec=importlib.util.spec_from_file_location(
  "soft_pickup_gate", pathlib.Path("$ROOT")/"scripts/tests/lib/soft_pickup_gate.py")
mod=importlib.util.module_from_spec(spec); spec.loader.exec_module(mod)
mod.exit_on_missing_pickup(bool(v.get("pickup")), "miner pickup")
print("PASS pool coordinator long-address path", flush=True)
PY
chmod +x "$ROOT/scripts/tests/pool_coordinator_long_address_e2e.sh"
