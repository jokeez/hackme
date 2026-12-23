# Escrow close/settle v2 — live, not complete

Status: **open-v2 is live from height 645000. Close, settle, and reopen v2 are live from height 655311** on hub and follower. Historical blocks below those heights still replay the kinds that were valid then. This document does not change historical replay and does not claim escrow v2 is complete. Remaining money-path checks stay open until the live gaps below are closed.

## Why a separate kind

A v2 open books canonical escrow from a committed receipt. Closing that row through the v1 body would mix two protocols in one replay path. The close and settle operations have their own kinds, their own receipts, and a future activation height that hub and witness must agree before any dispatcher accepts them.

Do not reuse `applyFuzzEscrowCloseV1` or `applyFuzzSettleV1` as the v2 appliers. The v1 close still normalizes the prepaid payer, treats a missing row as already closed, and can shrink a mismatched refund to the leftover balance. A v2 close rejects a body whose refund does not match the canonical remainder, credits only the stored debit account, and writes an immutable receipt in the same block transaction. A v2 settle pays only the canonical quote and does not shrink `pay_units`.

Long and short addresses stay distinct on-chain accounts. A close that names the legacy 16-hex form of a long debit is `address_mismatch`. Prepaid collapse stays limited to the local prepaid key and is not part of these kinds. The kernels do not read or write `orders_prepaid`.

A campaign without an accepted `fuzz_escrow_open_v2` receipt is `not_v2_escrow`. Legacy rows stay on the v1 path.

## Producer gate

The source producer emits close and settle v2 only when the next block is at or above `HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT` and the campaign has an accepted `fuzz_escrow_open_v2` receipt. Legacy campaigns stay on v1. Undo of an unstarted create stays on `fuzz_escrow_close_v1`, because that path still reverses the fee. The live hub and follower set `HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT=655311`.

A settle v2 body may carry the live event key `outbox:<campaign>:<id>`, including a 120-character campaign id. The close body names the stored debit and payer exactly. A long debit is not rewritten to the legacy 16-hex account. The producer holds a v2 close while any settle for that campaign is still pending, then refreshes the refund from the ledger before the close ships. Settles selected in the same block are requoted in selection order, so a later body names the remainder after the earlier quote. An `amount_mismatch` reject is not the end of that payout: the next queue rebuilds the quote and inserts the settle again.

The close kernel credits only the stored debit account. After an accepted close receipt, a separate local projection restores `orders_prepaid` only when this node already recorded that tenant claim as debited on the matching open. The projection credits the stored prepaid key. It does not merge a long on-chain account into a short account, and it does not invent a prepaid balance on a node that never held the claim.

v1 settle and v2 settle share one paid-event gate. A pay recorded by either path stops the other path from paying the same `event_id` again. At or above the close/settle activation height, a v1 close or v1 settle for a campaign with an accepted open-v2 receipt is `v2_escrow`. Below that height, and while the height is unset, historical v1 closes of those campaigns still replay. Undo of an unstarted create stays on `fuzz_escrow_close_v1`.

Reopen after a close-v2 receipt is `fuzz_escrow_reopen_v2` on the same activation height. The reopen kernel debits only the stored debit account and writes a receipt. A separate local projection debits `orders_prepaid` only when this node already credited that claim on the matching close. A long debit is not rewritten to the legacy 16-hex account. A campaign closed by v1 keeps `fuzz_escrow_reopen_v1`, including a v2-opened campaign closed before activation. At or above the activation height, v1 reopen of a campaign with a close-v2 receipt is `v2_escrow`.

## Still required before escrow v2 is complete

- A wall-clock Hunt complete must not close escrow while a leased shard can still submit. Late `run_floor` rows after close stay unpaid until a reopen drain.
- Hub dispatch must not lose the register race to a thin bootstrap resync. A minting-hub admin register needs a positive `budget_hmc`, and a Hunt `campaign_type` stays a Hunt config.
- `fuzz_escrow_reopen_v2` has not yet landed on the live chain. Live reopen stays unproven until a closed campaign with unpaid settles is drained.
- Same-block open, settle, close, and reopen stay covered by the replay harness on hub and witness.
- Deterministic rejection rolls back account and escrow effects before the receipt.
- Duplicate close or settle does not pay twice. A repeated settle operation id replays the first receipt and does not pay again.

## Out of scope for this boundary

- Address migration.
- Changing the live open activation height 645000.
- Declaring escrow v2 complete.
- Live treasury spends.
- Schema 31 and address migration.
