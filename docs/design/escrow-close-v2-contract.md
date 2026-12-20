# Escrow close/settle v2 — not activated

Status: **kernels landed, kinds unregistered**. `fuzz_escrow_open_v2` is live from height 645000. Close and settle still use `fuzz_escrow_close_v1` and `fuzz_settle_v1`. `fuzz_escrow_close_v2` and `fuzz_escrow_settle_v2` stay `unknown_kind` until `HACKME_ESCROW_CLOSE_V2_ACTIVATION_HEIGHT` is set on hub and witness. This document does not activate those kinds, does not change historical replay, and does not claim escrow v2 is complete.

## Why a separate kind

A v2 open books canonical escrow from a committed receipt. Closing that row through the v1 body would mix two protocols in one replay path. The close and settle operations have their own kinds, their own receipts, and a future activation height that hub and witness must agree before any dispatcher accepts them.

Do not reuse `applyFuzzEscrowCloseV1` or `applyFuzzSettleV1` as the v2 appliers. The v1 close still normalizes the prepaid payer, treats a missing row as already closed, and can shrink a mismatched refund to the leftover balance. A v2 close rejects a body whose refund does not match the canonical remainder, credits only the stored debit account, and writes an immutable receipt in the same block transaction. A v2 settle pays only the canonical quote and does not shrink `pay_units`.

Long and short addresses stay distinct on-chain accounts. A close that names the legacy 16-hex form of a long debit is `address_mismatch`. Prepaid collapse stays limited to the local prepaid key and is not part of these kinds. The kernels do not read or write `orders_prepaid`.

A campaign without an accepted `fuzz_escrow_open_v2` receipt is `not_v2_escrow`. Legacy rows stay on the v1 path.

## Still required before any activation

- Hub and witness run the same rules, and the producer emits these kinds only after that rehearsal.
- Live campaigns opened by v2 still close and settle on the legacy path until that cutover.
- Same-block open, settle, and close, plus omission of a selected close, stay covered by the replay harness.
- Deterministic rejection rolls back account and escrow effects before the receipt.
- Duplicate close or settle does not pay twice.

## Out of scope for this boundary

- Address migration.
- Changing the live open activation height 645000.
- Declaring escrow v2 complete.
- Live treasury spends.
- Setting the close/settle activation height.
