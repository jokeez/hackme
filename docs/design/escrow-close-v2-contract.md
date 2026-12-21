# Escrow close/settle v2 — not activated

Status: **kernels landed, gated producer landed, kinds unregistered**. `fuzz_escrow_open_v2` is live from height 645000. Close and settle still use `fuzz_escrow_close_v1` and `fuzz_settle_v1`. `fuzz_escrow_close_v2` and `fuzz_escrow_settle_v2` stay `unknown_kind` until `HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT` is set on hub and witness. While that height is unset, the producer keeps queueing the v1 kinds. This document does not activate those kinds, does not change historical replay, and does not claim escrow v2 is complete.

## Why a separate kind

A v2 open books canonical escrow from a committed receipt. Closing that row through the v1 body would mix two protocols in one replay path. The close and settle operations have their own kinds, their own receipts, and a future activation height that hub and witness must agree before any dispatcher accepts them.

Do not reuse `applyFuzzEscrowCloseV1` or `applyFuzzSettleV1` as the v2 appliers. The v1 close still normalizes the prepaid payer, treats a missing row as already closed, and can shrink a mismatched refund to the leftover balance. A v2 close rejects a body whose refund does not match the canonical remainder, credits only the stored debit account, and writes an immutable receipt in the same block transaction. A v2 settle pays only the canonical quote and does not shrink `pay_units`.

Long and short addresses stay distinct on-chain accounts. A close that names the legacy 16-hex form of a long debit is `address_mismatch`. Prepaid collapse stays limited to the local prepaid key and is not part of these kinds. The kernels do not read or write `orders_prepaid`.

A campaign without an accepted `fuzz_escrow_open_v2` receipt is `not_v2_escrow`. Legacy rows stay on the v1 path.

## Producer gate

The source producer emits close and settle v2 only when the next block is at or above `HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT` and the campaign has an accepted `fuzz_escrow_open_v2` receipt. Legacy campaigns stay on v1. Undo of an unstarted create stays on `fuzz_escrow_close_v1`, because that path still reverses the fee. The live hub process does not set the close/settle height.

A settle v2 body may carry the live event key `outbox:<campaign>:<id>`, including a 120-character campaign id. The close body names the stored debit and payer exactly. A long debit is not rewritten to the legacy 16-hex account. The producer holds a v2 close while any settle for that campaign is still pending, then refreshes the refund from the ledger before the close ships. Settles selected in the same block are requoted in selection order, so a later body names the remainder after the earlier quote. An `amount_mismatch` reject is not the end of that payout: the next queue rebuilds the quote and inserts the settle again.

The close kernel credits only the stored debit account. After an accepted close receipt, a separate local projection restores `orders_prepaid` only when this node already recorded that tenant claim as debited on the matching open. The projection credits the stored prepaid key. It does not merge a long on-chain account into a short account, and it does not invent a prepaid balance on a node that never held the claim.

v1 settle and v2 settle share one paid-event gate. A pay recorded by either path stops the other path from paying the same `event_id` again. At or above the close/settle activation height, a v1 close or v1 settle for a campaign with an accepted open-v2 receipt is `v2_escrow`. Below that height, and while the height is unset, historical v1 closes of those campaigns still replay. Undo of an unstarted create stays on `fuzz_escrow_close_v1`.

Reopen after a close-v2 receipt is `fuzz_escrow_reopen_v2` on the same activation height. The reopen kernel debits only the stored debit account and writes a receipt. A separate local projection debits `orders_prepaid` only when this node already credited that claim on the matching close. A long debit is not rewritten to the legacy 16-hex account. A campaign closed by v1 keeps `fuzz_escrow_reopen_v1`, including a v2-opened campaign closed before activation. At or above the activation height, v1 reopen of a campaign with a close-v2 receipt is `v2_escrow`.

## Still required before any activation

- Live campaigns opened by v2 still close and settle on the legacy path until that cutover.
- Same-block open, settle, close, and reopen stay covered by the replay harness on hub and witness.
- Isolated cutover rehearsal sets a future close/settle height on hub and witness together. Below that height the producer stays on v1. At the height, settle, close, and reopen ship as v2 and the matching witness imports them. After the first v2 block, a follower with the height unset cannot import that block. This rehearsal does not set the live height.
- Deterministic rejection rolls back account and escrow effects before the receipt.
- Duplicate close or settle does not pay twice.
- The hop script is on `dl.hackme.tech/dist/`, and the public rc20 feed still points at a payload whose updater does not verify `latest.json.sig`. A public hop off rc20 waits for the next signed feed.

## Out of scope for this boundary

- Address migration.
- Changing the live open activation height 645000.
- Declaring escrow v2 complete.
- Live treasury spends.
- Setting the close/settle activation height.
