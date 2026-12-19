# Forward escrow inclusion contract — implementation boundary

Status: **activation height passed**. Production hub and witness run the same binary with `HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT=645000`. The live tip is already past 645000, so the dispatcher accepts `fuzz_escrow_open_v2`. HTTP and dispatch stay default-off in code and are operator env flags; the live hub has both enabled. The first live local Dig open was included at block 645138 and replayed on the witness. A live pool Dig open was included at block 645187, registered on the coordinator only after launch, and replayed on the witness. A later pool Dig open that omitted `dig_package` was included at block 645303, launched on the coordinator, replayed on the witness, and closed. A 2026-12-19 read-only check at tip 647994 found those older Hunt escrow rows closed; the only open escrow was the running Hunt `hunt-bootstrap-mxml-20261219t141156z`. This is not a claim that escrow v2 is complete. See the [increment status and limitations](escrow-reservation-migration.md).

## Do not reuse historical v1 semantics

A new forward-versioned open must have a separate kind and a coordinated future activation. The existing `fuzz_escrow_open_v1` remains replayed as before. Do not add the new kind to live dispatch until all acceptance gates are met. Do not change existing activation heights, HMS handling, the historical phantom correction, or the header hash/state-root scheme.

The existing `applyFuzzEscrowOpenTx` cannot simply become the new applier:

- It conditionally updates local `orders_prepaid` before checking canonical HMC availability. A business rejection can otherwise leave an earlier local write in the enclosing transaction.
- It can reject on a stale matching wallet mirror even though the canonical account is funded. The new protocol must not use mirrors or local prepaid as block-validity inputs.
- A pre-existing campaign ID returns idempotent success without an immutable operation/body receipt. Existence of an escrow row alone does not prove inclusion of the requested operation.
- Campaign escrow and operation receipts are not part of the current account state-root digest. Matching roots alone are insufficient acceptance evidence: the replay harness must compare these tables explicitly as well.

These are constraints for the new applier, not permission to reinterpret historical blocks.

## Identity and terminal outcomes

Use an explicit protocol version, stable operation ID and campaign ID. Commit all fixed-unit terms and the debit/refund owner in the typed body. Reuse of an operation ID with different terms is a conflict, never an amendment. The same campaign cannot be opened under two different successful operations. The canonical body fingerprint must include the version/kind and exact protocol-defined fields, not local timestamps, local reservation state or an operator environment variable.

Store a durable canonical receipt on every node in the same block transaction as the operation's outcome. Required information: operation ID, campaign ID, body fingerprint, first terminal outcome (`accepted` or a deterministic rejection code), block height and transaction identity. Avoid assuming the final producer block hash is available inside the producer's application transaction; resolve block identity by the existing block index/commit relationship. Receipt identity and amount effects must be immutable on duplicate replay.

An identical retry of a **local reservation** currently acknowledges only request identity. It does not mean accepted, included, still funded or allowed to dispatch. A competing canonical spend can invalidate available funding after admission. A terminal rejected operation cannot be retried into success merely because funds arrive later; retry with a new operation/campaign according to an explicit client contract.

## Atomic apply

The committed applier depends only on canonical state, the body and committed block context. It checks all amount/fee relationships and canonical funding. Local prepaid projections and wallet mirrors do not authorize/reject it.

Use an operation savepoint or equivalent atomic subtransaction: a deterministic business rejection must roll back **all** account, escrow, fee, counter and mirror effects before recording its rejection receipt. Storage failures abort the block transaction, not convert to business rejection. Accept and receipt commit together. Duplicate acceptance must not debit again; duplicate rejection must remain rejected. A campaign-ID conflict must never overwrite an earlier receipt or escrow.

The local projection consumes canonical receipts idempotently using a durable cursor/operation marker. Its own changes and marker commit together. Receipt absence is not proof of cancellation. Do not charge prepaid twice after replay/restore, and do not let two customer claims spend the same custody.

## Selection/cancel handshake

Local durable states must distinguish unqueued reservation, queued, selected/in-flight and canonical terminal outcome. Queueing and reservation changes share one write transaction. The producer's selected batch must participate in the same serialization protocol as cancellation; removing a pool row is not proof that a previously selected body cannot commit.

Before selection, cancellation can atomically remove the queued intent and release availability with no canonical refund. Once selection can win, cancellation must await a terminal inclusion decision, or enqueue a canonical close after accepted inclusion. Reservations cannot be released based on a timeout, missing mempool row or process restart alone.

## Dispatch and recovery

Only an accepted receipt for the exact operation/body may create a dispatch outbox entry. Persist projection and outbox insertion together. Dispatch retries use a stable campaign/operation key accepted idempotently by the coordinator; a crash after external delivery but before local acknowledgement must not start duplicate work. Pending HTTP responses must not expose a spendable escrow fingerprint.

Restore tests must distinguish local snapshot restoration from chain recovery. After restoring an older snapshot, resync canonical blocks/receipts, reconcile pending selection and projection cursors, and only then enable dispatch. Never blindly requeue every pending row or refund every missing pool entry. After a new-version block exists, a binary that cannot replay it is not a supported rollback.

## Existing integration boundaries to migrate together

- Dig/Hunt/security-audit creates switch only when the next block requires v2. The gated path keeps the campaign row as `pending_escrow`, returns `pending` with `escrow: null`, and does not stamp a spendable budget or register coordinator work. Legacy `OpenFuzzEscrow` then refuses.
- Projection adopts that pending campaign after an accepted receipt and stores the admitted inner work config. HTTP admit that never created a campaign still inserts `awaiting_launch`.
- Cancel of a `pending_escrow` campaign releases the queued reservation. It does not push a coordinator cancel or run the legacy refund path.
- Escrow GET returns `pending` with `escrow: null` only while no canonical row exists. After inclusion the coordinator probe must see the open escrow row. Campaign GET stays `pending` / `spendable:false` until dispatch ACK. Hunt local run stays closed until launch.
- `fuzz_campaigns.go:rollbackNewCampaignEscrow` and the failed-rollback retry loop remain version-aware: a pending reservation is released, not refunded through the legacy undo path.
- Main chain and campaign/coordinator storage are separate transaction domains. The canonical receipt must be authoritative; local projection/outbox recovery must bridge them without pretending one SQL transaction commits all stores atomically.

## Acceptance gates before production wiring

- Two independently initialized stores, different wallet mirrors/prepaid projections, identical committed outcomes.
- Compare account roots **and** sorted canonical escrow/receipt/paid-event contents after every height.
- Actual byte-budget omission, real conflicting signed transfer, insufficient HMC/SUP, overflow boundaries, same-block open/settle/close.
- Duplicate accepted/rejected operation, altered body, campaign conflict, cancellation before/during selection.
- Fault injection after each write, before/after block commit, before/after projection commit, before/after external dispatch acknowledgement.
- Live SQLite snapshot + restore/resync; witness catch-up; legacy prebooked inventory/drain at an agreed checkpoint. Running campaigns stay held; only idle leftovers close by the unpaid-remainder path.
- Same supported rules on hub and witness before agreeing a future activation. No enforcement toggle or production migration is authorized merely by passing component tests.
