# Escrow reservation migration — increment 1

Status: **inert foundation, not a fix of production escrow admission**.

## Purpose

Current `OpenFuzzEscrow` still prebooks canonical state before its open appears in a committed block. This increment does not change that legacy path. It introduces private local-reservation primitives, with no HTTP, coordinator, block-applier or production call sites. Do not activate or deploy these primitives as a completed migration.

`reserveFuzzEscrowIntent` validates a fixed-unit open body and writes immutable local intent/reservation rows in one SQLite write transaction. It reserves:

- the canonical HMC account's availability;
- SUP separately when paying fees in SUP;
- both the tenant's local prepaid claim and canonical DevFee custody for tenant orders.

Local reservation availability is not a consensus rule. It must never affect witness block validity. Reservations do not change accounts, fees, wallet mirrors, prepaid balances, supply counters, or canonical escrow rows. No legacy economy body is enqueued.

A SQLite write lock is acquired before availability reads, including across independent DB handles/services. Reservation amounts are range-checked for SQLite signed integers and subtracted individually instead of relying on an overflowing SQL SUM. Identical body retries return the same hash; changed bodies for an existing campaign conflict; cancellation preserves the intent tombstone and releases availability without a refund.

The private cancel primitive is only safe for these **unqueued** intents. It must not become a public cancel path before selection/inclusion locking is implemented.

An identical local retry acknowledges identity only: a competing committed spend can consume the funds after reservation. It is not inclusion, continued funding, or permission to dispatch. The next implementation must follow the [forward inclusion contract](escrow-inclusion-contract.md), not simply reuse the historical v1 applier.

## Storage migration and recovery

Schema version 19 installs all three local tables and the resource index at database open, for both main and fuzz stores. The local DDL and singleton lock initialization commit atomically. Admission/cancel no longer create or repair schema: a missing lock row fails closed. No HTTP, coordinator or block path calls these primitives, and this schema bump does not activate a new consensus rule.

The migration is idempotent over an earlier foundation database: pending reservations and cancelled tombstones are preserved. Tests model an upgrade from version 18, close/reopen both store types, verify pending units/tombstones and unrelated metadata, and force a late DDL failure to verify rollback of the local migration. This is a storage-component rehearsal, not the full binary/chain backup-and-restore acceptance test.

## Tests in this increment

`go test -race ./internal/chain -run '^TestEscrowReservation' -count=5`

- Producer-only reservation with two separate databases: identical roots before and after each omitted-open committed-set application, including distinct primary-wallet mirrors.
- Cancel and duplicate cancel without canonical effects; cancelled intent cannot resurrect.
- Durable intent/reservation survives actual DB close/reopen; immutable retry and conflicting body.
- Eight independent DB connections compete for a single available budget; exactly one admission.
- Competing committed legacy open consumes reserved funds identically on producer/witness; cancellation cannot recreate them and further admission fails.
- Real Ed25519-signed HMC transfer consumes reserved funds on both stores despite producer-only reservation and different wallet mirrors. Sender/recipient balances, nonce, included history and roots agree. Replay cannot spend the nonce again; cancelling the reservation creates no refund.
- Injected failure on the second resource insert rolls back both the intent and earlier resource; retry after removing the fault succeeds.
- SQLite `VACUUM INTO` snapshot of a live WAL store restores to an isolated database with matching account root, immutable pending identity, cancellation tombstone and enforced reservation availability; later source changes do not leak into the restore.
- Two tenant claims cannot reserve the same DevFee custody; custody alone does not substitute for a prepaid claim.
- SUP fee reservation and missing primary-wallet mirror.
- Actual `truncateCommittedSetToBudget` omission: three individually bounded, padded valid legacy-open envelopes exceed the real byte cap; two included opens debit equally on two databases while the reserved third remains unbooked. Cancel releases only the local reservation; roots and balances match at each subsequent component-block height.

This is a component harness, not a networked producer/import/PoH test. Both empty-set omission and the real byte-budget helper are covered; the padded-envelope fixture does not exercise queue selection or a production pending-open implementation. Canonical new-version inclusion receipts, paid-event/escrow digests, crashes during inclusion and coordinator dispatch are **not yet covered**. Passing it does not close issue #2.

## Required next increments

1. Explicit forward-versioned open and canonical immutable operation receipt. Preserve historical v1 replay and existing activation heights. Select any future gate only after rehearsal.
2. Per-operation all-or-nothing application: deterministic business rejects must leave no partial prepaid/account/fee writes. Witness must not depend on local prepaid or wallet mirrors.
3. Same-transaction queueing/reservation and selection-aware cancel. Inclusion wins or cancel wins; never release a reservation solely because a pool row was deleted after selection.
4. Durable local prepaid projection/reservation reconciliation from canonical receipts; replay and crash recovery must not debit or refund twice.
5. `pending` HTTP/client status and durable dispatch outbox. Only an accepted included open can yield a spendable escrow fingerprint or worker campaign.
6. Per-height adversarial replay matrix including actual byte cap, conflicting transfers, duplicate operation/changed body, open+settle+close, fee boundaries, differing env/clock and crash points.
7. Legacy prebooked-row inventory and drain at a matching checkpoint. Never reconcile by blanket refunds, repeated phantom reversal or silent changes to old block semantics.
8. Upgrade/restore rehearsal; deploy the same rules on hub and witness before agreeing a future activation. After a new-version block exists, unsupported binary downgrade is not a safe rollback.

Keep stronger body-bound owner proofs and exchange reserve-policy unification as separate reviewed changes. No mainnet activation or access policy is changed here.
