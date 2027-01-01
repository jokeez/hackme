# Fuzz campaign escrow (Dig smoke 20/80 · Dig Deep 40/60)

> **Hunt campaigns** use a separate **50/50** split — see [HUNT_ECONOMICS.md](HUNT_ECONOMICS.md).
> **Dig Deep** uses **40/60** (`DeepRunsPoolShare` in `internal/fuzzescrow`) — more of the escrow pays verified runs.
> Tables below describe the **smoke Dig / Scan 20/80** default unless noted.

## Split

| Pool | Share | Pays when |
|------|-------|-----------|
| Runs | 20% | Each verified pool work submit (`PayFuzzRun`) |
| Bounty | 80% | First medium/high/critical finding (`PayFuzzBounty`). Orders opened before block 550,000: 5% fee to treasury at payout. Economics v2 orders: no payout fee — the 10% order fee (5% burn + 5% platform) was taken at open. |
| Unique crash bonus | ≤1% of bounty (cap 0.01 HMC) | First **crash-class** finding (`PayFuzzCrashBonus` / settle kind `crash_bonus`) — does **not** close bounty; detector/property noise does not qualify |

Unused bounty (no winner) is **refunded** on `FinalizeFuzzEscrow` / cancel: to the **primary wallet** for local escrows, or to **Orders tenant prepaid** when `payer_address` is set (hub pool Dig/Hunt). Crash bonus already paid is not refunded.

## Live fields (`GET .../escrow`, also on campaign GET + pulse)

| Field | Meaning |
|-------|---------|
| `spent_runs_hmc` | Runs pool paid so far (= `runs_paid_hmc`) |
| `locked_bounty_hmc` | Bounty still locked (pool − main bounty − crash bonus) |
| `runs_remaining_hmc` | Unspent runs pool |
| `refundable_hmc` | What would refund on finalize/cancel now |
| `refund_path` | Machine-readable path: `finalize_or_cancel_refunds_unused_runs_and_locked_bounty` / `…_runs_only` / `already_closed` |

## API (local node)

- `POST /api/fuzz/campaigns` with `"budget_hmc": 10.0` opens escrow (requires `budget_runs` ≥ 8, **budget_hmc ≥ 0.5 HMC**, per-run slice ≥ 0.0001 HMC).
- `POST /api/fuzz/pool/settle` (admin): `{ "kind": "run|finding|crash_bonus|finalize", "campaign_id", "miner_address", "severity", "event_id" }`.
- `GET /api/fuzz/campaigns/{id}/escrow` — escrow state + live fields (auth: report token or admin; not public). Live public nginx on hub `f3e40802` proxies this authenticated GET. Without a valid token the node answers 401. The previous live hub binaries `0aceee5b`, `1ef599d5`, `ae8e1cba`, `f6947483`, `739947ed`, `b041ee16`, `b2aac534`, `42ed7a96`, and `9ead406b` are historical. This is not a claim that escrow v2 is complete.
- `GET /api/fuzz/campaigns/{id}/proof-bundle` — report + findings + escrow (report token).

## Coordinator settle `event_id`

Stable key for idempotent run/finding/crash/finalize credits:

`outbox:<campaign_id>:<outbox_row_id>`  
example: `outbox:cve-libheif-day2:1842`

Do **not** use bare `outbox:<id>` — low ids collide across campaigns / coordinator resets when customer nodes already applied bootstrap `outbox:1..N`.

Ops (no DB wipe): `scripts/ops/bump_fuzz_settle_outbox_seq.sh` (hub sequence floor) + `scripts/ops/replay_fuzz_escrow_settle.sh <campaign_id>` for unpaid escrow after deploy.

## Money path clarity

| Signal | What it is | Not |
|--------|------------|-----|
| Coordinator `workers[*].payout_hmc` / `total_payout_hmc` | Off-chain **PoH/work** accrual | Fuzz escrow credits |
| Fuzz campaign escrow (`runs_paid` / bounty) | On-node **fuzz** settle via `ApplyFuzzSettleOnce` | PoH pool settlement |

A fuzz worker can show `payout_hmc=0` while still earning from campaign escrow.

## CLI

```bash
hackme-fuzzing campaign create -title "guard" -runs 100 -budget-hmc 5 -pool \
  -wasm-hex "$(xxd -p guard.wasm | tr -d '\n')"
```
