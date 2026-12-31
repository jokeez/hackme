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

The close kernel credits only the stored debit account. After an accepted close receipt, a separate local projection restores `orders_prepaid` only when this node already recorded that tenant claim as debited on the matching open. The projection credits the stored prepaid key and leaves that refund spendable. It does not merge a long on-chain account into a short account, and it does not invent a prepaid balance on a node that never held the claim. A reopen reserves the runs amount only while that reopen is queued, and the reservation does not cover prepaid already held by another campaign.

v1 settle and v2 settle share one paid-event gate. A pay recorded by either path stops the other path from paying the same `event_id` again. At or above the close/settle activation height, a v1 close or v1 settle for a campaign with an accepted open-v2 receipt is `v2_escrow`. Below that height, and while the height is unset, historical v1 closes of those campaigns still replay. Undo of an unstarted create stays on `fuzz_escrow_close_v1`.

Reopen after a close-v2 receipt is `fuzz_escrow_reopen_v2` on the same activation height. The reopen kernel debits only the stored debit account and writes a receipt. A separate local projection debits `orders_prepaid` only when this node already credited that claim on the matching close. A long debit is not rewritten to the legacy 16-hex account. A campaign closed by v1 keeps `fuzz_escrow_reopen_v1`, including a v2-opened campaign closed before activation. At or above the activation height, v1 reopen of a campaign with a close-v2 receipt is `v2_escrow`.

Admin `GET /api/fuzz/escrow/v2/open-inventory` lists still-locked rows (`open` or `bounty_paid`) that already have an accepted open-v2 receipt. Hunt leftover after a finding sits in `bounty_paid` until close; that remainder is still locked. Legacy inventory stays the complementary list. `GET /api/fuzz/escrow/v2/open-drain-plan` is the matching read-only v2 drain plan. Both reads are non-mutating. A paused campaign stays `hold_until_idle`. The settle ticker retries unpaid-remainder close when a campaign is already completed or cancelled and the escrow stayed locked. A locked escrow whose campaign row is missing stays `hold_for_review`; the ticker does not invent a close or refund. Pending coordinator settles whose campaign has no hub escrow also stay `hold_for_review`. Running work stays open. Drain refusal leaves the row locked. None of this declares escrow v2 complete.

## Still required before escrow v2 is complete

Live recovery on 2026-12-24 closed several money-path holes. It is not a completion claim.

- Wall-clock close now waits for leased shards, and hub close refuses while coordinator `work_leased` is above zero. `hunt-bootstrap-gpslib-20261222t221136z` later closed with no unpaid floor left pending.
- Later bootstrap Hunts after that deploy registered as Hunt campaigns with a dispatch key. `hunt-bootstrap-minimp3-20261222t061236z` and `hunt-bootstrap-cj5-20261222t141050z` stayed unpaid Dig rows with duration 0. Those two escrows were cancelled and refunded. No Hunt settle was invented for the duration-0 rows.
- `fuzz_escrow_reopen_v2` landed at height 662243 for `hunt-bootstrap-parson-20261221t141302z` and `hunt-bootstrap-cwalk-20261221t221247z`. The five late `run_floor` rows paid once, the outbox ACKed, and both campaigns closed again. Follower imported the same reopen receipts.
- Older tenant campaigns with a stored payer were reopened on the v1 path, because they have no close-v2 receipt. Pending floors with a live work row, and later pending floors whose work row had already been cold-purged, paid once and the campaigns closed again. An outbox row that was already applied ACKed without a second pay.
- Seven older campaigns opened before economy-in-block height 618595, with an empty payer and an empty debit. Reopen v1 names the hub wallet. A 2026-12-24 reopen of `hunt-bootstrap-cjson-20261120t102954z` was rejected `insufficient_balance`, and the identical body could not be queued again. The producer now requeues that rejected reopen. On 2026-12-25 the five campaigns whose unpaid run pool fit the hub wallet were reopened, the pending floors paid once, and the campaigns closed again. Follower imported the same rows. Do not rewrite the payer.
- `hunt-bootstrap-oniguruma-20261120t102915z` and `hunt-bootstrap-oniguruma-20261120t102954z` each had one pending `run_floor`. Reopen v1 debited the current hub node wallet `HMC-dfc143732a1fc3bc`, not `HMC-381c0c5e2cfcc714`. On 2026-12-29 the operator authorized a treasury top-up. A first transfer of 52 HMC went to `HMC-381c0c5e2cfcc714` and did not fund the reopen. The node wallet then received 16 HMC. Each campaign was reopened alone, the floor paid once, and the campaign closed again. The unused run pool returned to the node wallet. Payer was not rewritten. Do not reopen these two again.
- `hunt-customer-byte-20261107t202747` still has 8 pending `run_floor` rows and no hub escrow. Created 2026-11-07, before the 2026-11-12 hub-escrow register gate. Coordinator campaign is `completed`. The eight named work items `1170777`–`1170784` are gone. Hub has no campaign row, no escrow row, and no open-v2 receipt. The hub cannot pay that campaign. Do not invent a payout, ACK the unpaid miner rows, or rewrite production SQL. These rows stay an operator hold.
- `hunt-asan-medium-20261016t085421z` still has two pending finding rows and no hub escrow. Created 2026-10-16, before the same gate. Coordinator campaign is `completed` with no named work items on those two settles. One pending miner prefix is the operator miner `HMC-91fe007e4036c602`; that does not create a hub escrow or a pay path. The hub cannot pay that campaign. Same hold: no invented payout.
- Four smoke finalize rows still sit pending with no hub escrow: `smoke-hubok-1794397017`, `smoke-hubok-1794397049`, `smoke2-1794398175-ok`, and `smoke-alg-1794399068`. Created 2026-11-11. Each has an empty miner. Finalize is not a miner payout. The hub cannot close a missing escrow and must not ACK these as paid.
- Live re-read on 2026-12-30: coordinator `coordinator_fuzz.db` still has exactly those 14 pending settles across 6 campaigns, 240311 applied settles, no applied rows for the six hold campaigns, and hub `hackme.db` has no matching escrow, campaign, or open receipt. Hub settle ticker continues to log `hold_for_review`. No payout, ACK, or SQL rewrite was done.
- Live re-read on 2027-01-01 after hub `6a0b19d9`: the same 14 pending settles across the same 6 campaigns remain. Outbox applied count is still 240311. Hub still has no matching escrow, campaign, or open receipt for those campaigns. Holds stay `hold_for_review`. No payout, ACK, or SQL rewrite was done. Escrow v2 is not complete.
- Publish-scoped settle pull only lists campaigns with a local open or `bounty_paid` escrow, so those historical pending rows were invisible to the hub ticker. The ticker now lists the coordinator outbox with the admin token and logs `hold_for_review` for a campaign that has pending settles and no hub escrow. The drain-read admin inventory is `GET /api/fuzz/escrow/v2/pending-no-escrow`. On live hub `6a0b19d9`, loopback without a token returns 401, and loopback with the admin token returns 200 drain-read. Public nginx still returns 403. The scan does not ACK, pay, or close. New pool registration still requires a live hub escrow. The 14 pending coordinator_fuzz settles across 6 campaigns remain an operator hold. Work items are gone. Hub has no escrow, campaign, or open receipt for those campaigns. Ticker hold is `hold_for_review`. Do not invent payouts. Escrow v2 is not complete.
- Same-block open, settle, close, and reopen stay covered by the replay harness on hub and witness.
- Deterministic rejection rolls back account and escrow effects before the receipt.
- Duplicate close or settle does not pay twice. A repeated settle operation id replays the first receipt and does not pay again.

## Out of scope for this boundary

- Address migration.
- Changing the live open activation height 645000.
- Declaring escrow v2 complete.
- Live treasury spends.
- Schema 31 and address migration.
