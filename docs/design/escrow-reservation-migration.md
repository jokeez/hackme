# Escrow reservation migration — inert increments 1–2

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

This is a component harness, not a networked producer/import/PoH test. Both empty-set omission and the real byte-budget helper are covered; the padded-envelope fixture does not exercise queue selection or a production pending-open implementation. Canonical new-version inclusion through the real dispatcher, full paid-event digests, crashes during inclusion and coordinator dispatch are **not yet covered**. The separate kernel tests below cover receipts and full escrow rows at the transaction-component level only. Passing it does not close issue #2.

## Canonical booking kernel (increment 2, still inert)

`applyFuzzEscrowOpenV2Kernel` is an unregistered, private transaction kernel for a proposed `fuzz_escrow_open_v2` body. No HTTP, producer selection, committed-set dispatcher, projection or coordinator calls it. Its legacy-shaped prototype body is not a published client API. The separate [stage-1 public serialization contract](escrow-v2-body-contract.md) now specifies strict canonical decoding and fingerprints without local-only fields; it is deliberately not bound to this prototype yet. A tested binding increment must reconcile these bodies and rejection identities before any registration.

Schema v20 adds `fuzz_escrow_open_receipts` to the main chain store only, with one accepted operation per campaign enforced by a unique partial index. It changes no existing rows. Main/fuzz stores report the same current schema version, but the fuzz-only store has no canonical receipt table. A boundary test verifies that main-store open still installs the receipt schema after a fuzz-only open at that same version; the version is not used to skip the main migrations.

The kernel uses canonical accounts and block context, never local prepaid, wallet mirrors, reservation state or the wall clock. It books HMC escrow and HMC/SUP fee effects inside an operation savepoint. A deterministic business rejection rolls back attempted effects before inserting its receipt; storage errors roll back the operation and must abort the enclosing block. The receipt commits only with the enclosing block transaction. The first operation ID/body result is immutable: identical retries return the first outcome/height, changed bodies conflict, and accepted campaign identities remain tombstoned even if an old undo deletes the escrow row.

Tests compare account roots plus full sorted escrow, receipt and SUP-history rows across two independently initialized stores with deliberately different local prepaid and wallet balances. Coverage includes accepted/rejected retries, changed bodies, campaign conflicts, late platform overflow, counter/amount bounds, insufficient SUP, injected escrow/receipt insert failures and rollback of the outer transaction. A SQLite scalar-function fault cancels the request during receipt insertion: savepoint cleanup uses a non-cancelled context and leaves no partial canonical writes even if an erroneous caller commits after the hard error. This defensive test does not relax the caller's obligation to abort the block on every storage/cleanup error. Receipt schema upgrade from v19 and reopen preserve the outcome; migration DDL/index failure rolls back atomically.

For the full repository suite, build the security WASM fixtures first (see `scripts/build_security_task_pack.sh`). In a checkout with `rustc` available but `tasks/artifacts/security/rust_script_push_bounds_guard.wasm` absent, two existing `cmd/fuzzingclient` wizard tests fail rather than skip; this is not an escrow test failure.

This kernel intentionally leaves wallet/prepaid projection unchanged. Connecting it without completing projection, selection-aware cancellation and dispatch gating is unsafe. It has not been exercised through real block production/import, and no activation gate has been installed.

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

## Pre-merge audit hardening (2026-12-14)

The private kernel now has its own fixed-width terms structure: `budget_runs`
is `uint64` with an explicit signed SQLite range gate. It no longer embeds the
historical v1 body. Local reservation converts its legacy-shaped input to these
terms; `created_at` and `debit_wallet` are neither stored in the immutable intent
body nor hashed. Changing only those local fields is a retry, not a conflict.
The legacy v1 body and applier are unchanged.

Reservation and kernel share `escrowV2TermsCode`, including exact fee spelling,
supported split labels, identifier bounds, positive payable run pool, arithmetic
and signed-storage bounds. This private gate is not yet the public API binding:
it still permits a fee-free empty asset inherited from the prototype, and does
not define exact percentage allocation. Public decoding, authorization, price
construction and a reviewed public-body binding remain prerequisites to wiring.
Local intent hashes retain their separate domain; they are not receipt hashes.

Invalid UTF-8 is rejected before canonical receipt hashing, rather than silently
normalized by JSON encoding. A dedicated v2 counter reader treats malformed,
empty, negative or overflowing burn metadata and query failures as hard errors;
only a missing counter defaults to zero. The fail-open legacy `metaUint` helper
is deliberately unchanged to preserve historical replay.

Regressions cover local-metadata retries, reservation/kernel rejection agreement,
UTF-8 in each string, a run count above the 32-bit signed range, signed overflow,
and corrupt HMC/SUP counters with no partial canonical effects. The byte-budget
component fixture now pads an ignored legacy JSON member, not the campaign ID;
it is still not a strict-v2 decoder or real network producer/import test.

Local validation: targeted escrow race tests, full chain/store/block package
suites, package vet and diff whitespace checks pass. The earlier full-repository
build-isolation limitation remains: `bwrap` network namespace setup is denied on
this host. No production path, activation height or deployment is changed.

An audit follow-up also covers pending rows from the immediately previous local
prototype. On retry, a mismatched identity is upgraded only when the stored JSON
is exactly the old typed encoding, its old domain hash verifies, and its validated
economic terms equal the requested terms. The row rewrite uses the same SQLite
write lock/transaction and preserves all resource reservations. Corrupt bodies,
corrupt hashes, changed economic terms and terminal rows are not upgraded. This
compatibility path does not rewrite canonical receipts or historical blocks.
