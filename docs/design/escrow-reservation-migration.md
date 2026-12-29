# Escrow reservation migration

Status: **activation height passed**. Hub and witness set `HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT=645000`, and the live tip is already past that height. New Dig/Hunt/security-audit creates refuse the legacy prebook. The first live local Dig open was included at block 645138 and replayed on the witness. A live pool Dig open was included at block 645187, registered on the coordinator only after launch, and replayed on the witness. A later pool Dig open that omitted `dig_package` was included at block 645303, launched on the coordinator, replayed on the witness, and closed. A 2026-12-19 read-only check at tip 647994 found the previously noted older Hunt escrow rows closed; the only open escrow was the running Hunt `hunt-bootstrap-mxml-20261219t141156z`. This is not a claim that escrow v2 is complete.

The sections below keep the original increment history. Later gated sections describe the producer, HTTP, dispatch and live operator height.

## Purpose

Current `OpenFuzzEscrow` still prebooks canonical state before its open appears in a committed block while the next block is below the configured v2 height. Increment 1 introduced private local-reservation primitives. Those primitives later became the pending path used after activation; they are not a completed production migration by themselves.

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

`applyFuzzEscrowOpenV2Kernel` is an unregistered, private transaction kernel for a proposed `fuzz_escrow_open_v2` body. No HTTP, producer selection, committed-set dispatcher, projection or coordinator calls it. The reviewed binding increment now aliases the [public serialization contract](escrow-v2-body-contract.md) and uses its canonical encoder and fingerprint. Historical v1 bodies and replay remain unchanged.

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
and signed-storage bounds. The binding increment delegates public terms to
`escrowv2.Body.ValidateTerms` and adds the chain custody check. Empty fee assets
are rejected for new admissions; only verified persisted legacy pending rows
retain a local compatibility path. Exact percentage allocation, authorization
and price construction remain separate prerequisites to wiring.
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

## Durable pending ownership (stage 2 storage increment, still inert)

Schema v21 installs `local_fuzz_escrow_pending_owners` in the main chain store
only. It records authenticated owner, operation/campaign IDs, public canonical
body/fingerprint and `unqueued`/`cancelled` state. Its single CREATE statement is
atomic. Upgrade from v20 and reopen preserve existing intent/reservation rows;
fuzz-only open deliberately does not install ownership, and a subsequent main
open at the same schema version still does.

`admitEscrowPendingV2` requires the authenticated debit owner, or authenticated
prepaid payer paired with designated custody. It writes owner, local intent and
all resource reservations atomically under the existing SQLite write lock before
any campaign exists. A matching retry returns local identity/status only, never
proof of continued funding, inclusion or permission to dispatch. Operation/body
changes and existing legacy intents conflict; legacy rows require explicit
reconciliation, not automatic adoption. Ownerless reserve/cancel helpers reject
owner-bound campaigns under that same lock.

`cancelUnqueuedEscrowPendingV2` requires the stored owner and atomically writes
both cancellation tombstones and releases local resources without refunding any
balance. Any operation receipt, accepted campaign receipt tombstone, or existing
canonical escrow blocks this primitive; receipt projection must resolve those
cases later. A rejected receipt is not permission for this helper to release
resources. Selected/in-flight operations are not implemented and must never be
passed here through a future integration.

Tests cover owner rejection, immutable retries, no canonical/pool effects,
owner-insert failure rollback, late reservation-delete failure rollback, legacy
helper fencing, same-operation inclusion and different-operation accepted
campaign tombstones after escrow removal. These are component tests, not the
required producer/import crash/recovery harness.

No HTTP endpoint, campaign creation, queue selection, prepaid projection or
worker dispatch calls these primitives. Stage 2 as an end-to-end pending API is
**not complete**. The dispatcher still rejects `fuzz_escrow_open_v2` as unknown;
no activation height, v1 replay, HMS, header hash or historical correction changes.

## Selection/cancel handshake (stage 2 storage increment, still inert)

Schema v22 adds `local_fuzz_escrow_pending_delivery` in the main chain store
only, beside — not inside — `economy_pool`, so the live selector never sees an
unregistered kind. One row per operation, state `queued` or `selected`; a
selected row carries a 1–128 byte selection key and a queued row carries none.
No row means `unqueued`. There is no timeout, lease or expiry column.

Every lifecycle step takes the same SQLite write lock as admission:

- `queueEscrowPendingV2` requires the stored owner and refuses cancelled or
  canonically resolved operations. Queueing an already queued or selected
  operation returns its current state and never downgrades it.
- `selectEscrowPendingV2` re-decodes the stored canonical body, checks its
  fingerprint, operation and campaign, and **commits** `selected` before
  returning bytes. A failed write returns no bytes. The same key returns the same
  bytes again; a different key is refused. An included operation is never
  offered again.
- `cancelQueuedEscrowPendingV2` removes the queue row, writes both tombstones and
  releases reservations in one transaction, with no refund. Selected operations
  are refused with `errEscrowPendingSelected`, also after a restart, and keep
  their reservations: once selection can win, only the canonical outcome may
  resolve them. `cancelUnqueuedEscrowPendingV2` keeps refusing queued operations.

Tests cover owner checks, idempotent queue/select, the persisted selection key
across a fresh service on the same store, refused cancel after selection,
refusal of included operations, rollback of a failed select and a failed queued
cancel, and that cancellation leaves no queue row behind for the producer. Both
schema tests check the v21 upgrade, the row constraints and the fuzz-only
boundary.

Still not implemented: a producer that calls `selectEscrowPendingV2`, release
of a selected operation on a committed rejection or omission, restart
reconciliation against canonical receipts, and any HTTP or dispatch caller.
These rows never reach a block.

## Receipt reconciliation (stage 4 component increment, still inert)

The previous section describes the boundary at #253. The next component adds
`reconcileEscrowPendingV2`, with no startup, HTTP, producer or dispatcher callers.
Schema v23 installs a main-store-only local reconciliation journal; v22 delivery
and v21 owner tables are unchanged. The per-operation journal is an idempotency
cursor, not a canonical receipt or a global height cursor. Main open installs it
even after a fuzz-only open at the same schema version.

Reconciliation takes the admission/selection SQLite write lock, decodes the
stored canonical body, verifies owner, operation/campaign and fingerprint, then
requires a matching committed canonical receipt. Unknown rejection outcomes and
mismatched identities fail closed. Absence of a receipt never proves omission,
resets selection or releases resources. There is no wall-clock timeout.

For a known rejection, the journal write, delivery-row deletion, intent terminal
marker and resource deletion commit atomically. Neither canonical balances nor
local prepaid are credited/debited. An accepted receipt for another operation
on that campaign, or an existing canonical escrow, blocks automatic rejection
release for explicit reconciliation.

For acceptance, the journal exposes `accepted_pending_projection` and retains
all reservations and the selected delivery row. It does NOT create a campaign,
consume prepaid or authorize dispatch. The accepted reservation must only be
released in the later atomic prepaid/campaign projection transaction. This is
not a completed stage-4 projection implementation or a completed pending API.

Tests cover missing-receipt retention, accepted/rejected matching receipts,
idempotency via a fresh Service, late journal-insert failure rollback, changed
receipt hash/campaign and unknown outcomes, schema v22 upgrade, actual DB reopen
journal/resource persistence, and main/fuzz-only boundaries. Full producer/import,
backup/restore, committed omission reconciliation and dispatch ACK crash rehearsals
remain activation gates. V1 replay, HMS, header hashing and historical correction
heights are unchanged; v2 remains an unregistered kind.

Audit hardening: reconciliation verifies the local terms hash/JSON, pending
intent and the exact resource kind/address/unit set before first consumption.
Missing, mutated or extra resources fail closed without journalling. Rejected
release verifies its postconditions (cancelled intent, no delivery/resources)
before inserting the journal, including protection against silently ignored
writes. Accepted retries verify retained resources; rejected retries verify the
terminal release invariants instead of blindly trusting the journal.

Review follow-up: terminal journal status is only exposed while its canonical
receipt still matches operation, campaign, body hash, outcome and height. An
orphan journal fails closed, including when reporting an admission retry. The
journal INSERT must affect exactly one row before commit; a trigger that silently
ignores it rolls back the entire release rather than losing the idempotency marker.

## Accepted prepaid/campaign projection (stage 4 completion, still inert)

Schema v24 adds two main-store-only tables:

- `local_fuzz_escrow_pending_configs` — sealed work payload (`campaign_type`,
  title, target, task id, compact config object) bound atomically with pending
  admission. The economic `escrowv2` body still has no harness/routing fields; the
  hub must not reconstruct them from a later catalog.
- `local_fuzz_escrow_projections` — durable marker for one accepted operation
  (`body_hash`, `config_hash`, inclusion height, `prepaid_debited`).

`admitEscrowPendingV2` now requires the sealed work bytes. A retry must present
the same body and the same config hash/JSON. Cancellation and rejected
reconciliation keep the sealed config as an identity tombstone while releasing
reservations; a later admit of the same operation still has to present those
bytes.

`projectEscrowAcceptedV2` is the atomic local projection. It requires journal
state `accepted_pending_projection`, a matching accepted receipt, retained
reservations, the sealed config, and an existing canonical
`fuzz_campaign_escrow` row from the open kernel. In one transaction it:

1. debits `orders_prepaid` by `DebitUnits` when a prepaid reservation exists
   (exactly once; short claims fail closed and change nothing);
2. inserts `fuzz_campaigns` with status `awaiting_launch` and the sealed
   config_json — runners and pool sync only select `planned`/`running`, so this
   is not launchable via the old create/register paths;
3. inserts the projection marker;
4. deletes the delivery row and all reservations.

It never moves canonical HMC/SUP. Idempotent retries verify the launch-locked
campaign, marker and released resources. Delivery/admit status reports
`projected` only while the marker still joins the journal, receipt and sealed
config.

Still not implemented: dispatch outbox, producer/HTTP callers, unlocking
`awaiting_launch` into runnable work, or any activation of the v2 kind.

## Dispatch outbox (stage 5 storage increment, still inert)

Schema v25 adds `local_fuzz_escrow_dispatch_outbox`: one row per projected
operation with a stable `dispatch_key` (hash of operation/campaign/body), status
`pending` or `acked`, and an ACK token (1–128 bytes) once acknowledged.

- `enqueueEscrowDispatchV2` requires a successful projection. It inserts a
  `pending` row and leaves the campaign at `awaiting_launch`. Retries are
  idempotent. No coordinator HTTP is called.
- `ackEscrowDispatchV2` records a durable external ACK. The same token may be
  replayed after a crash; a different token fails closed. Only on ACK does the
  campaign flip `awaiting_launch` → `planned` (still not selected by runners from
  this package; sealed `auto_runner` remains `"0"` in tests).
- Delivery/admit status reports `dispatch_pending` or `dispatched` while the
  outbox row still joins the projection, receipt and sealed config.

Still not implemented: real coordinator send/dedup, producer/HTTP, or kind
activation.

## Replay harness (stage 6 component matrix, still inert)

`escrow_v2_replay_harness_test.go` stitches hub/witness stores with divergent
local prepaid/wallet mirrors and compares **account roots plus** sorted
`fuzz_campaign_escrow` / `fuzz_escrow_open_receipts` / `sup_tx_history` via
`escrowV2CanonicalSnapshot`. Coverage:

- dual-store private-kernel include + immutable receipt replay;
- signed competing transfer draining custody, then open → `insufficient_balance`,
  rejected reconciliation releasing only local reservations;
- selected body omitted from component heights (empty block, no kernel) keeps
  selection and reservations; no receipt;
- live dispatcher still hard-fails `unknown_kind` if a v2 body is placed in a
  committed set (regression lock);
- projection insert fault and dispatch ACK fault roll back without canonical
  drift; ACK token replay is idempotent.

Explicitly **out of this stage**: AppendPoHBlock/ImportPoHBlock with v2, byte-cap
omission of a *registered* v2 body, same-block open+settle+close v2 (settle/close
kinds do not exist), producer calling `selectEscrowPendingV2`, or activation.

## Recovery rehearsal (stage 7 component, still inert)

Schema **v26** widens `local_fuzz_escrow_reconciliation` to accept
`state='omitted' AND outcome='omitted'` (explicit producer/import certification
only). Upgrade rewrites older CHECK constraints and preserves existing journal
rows.

`recoverEscrowLocalV2` scans unqueued owners in operation-id order and advances
each cursor that a matching canonical receipt can move: reconcile → project →
enqueue. It never ACKs dispatch, never requeues, never refunds, and never
treats a missing receipt as omission. Safe after `VACUUM INTO` restore when
canonical receipts are already present (or have been resynced).

`releaseEscrowSelectedOmissionV2(operationID, selectionKey, committedHeight)` is
the sole release path for a selected body without a receipt. Wrong key, height
≤0, an existing receipt, or a non-selected delivery fail closed. Idempotent on
the same height/hash.

Coverage: snapshot restore + recover to `dispatch_pending`, selected-without-
receipt retention (no blind refund/requeue), omission release + status
reporting without a receipt join, refusal to omit a receipted body. The
replay harness drives `AppendPoHBlock` / `ImportPoHBlock` once a concrete
activation height is set, and a height-keyed selection omitted from that
committed block releases reservations. Default activation still leaves the
kind unregistered. A custom selection key with no committed height still
retains the hold. A binary that cannot replay `fuzz_escrow_open_v2` is not a
safe rollback.

## Gated producer / import / recovery

`HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT` defaults to the far-ahead sentinel
`1<<62`. While it is unset:

- the live dispatcher still hard-fails `fuzz_escrow_open_v2` as `unknown_kind`;
- the producer does not select local pending rows;
- v1 `OpenFuzzEscrow` / Dig / Hunt paths are unchanged.

When a concrete height is configured, and only at/above that height **and** the
existing economy-in-block height:

- the producer selects queued bodies with `selectEscrowPendingV2` and a height
  key, without inserting them into `economy_pool`;
- `AppendPoHBlock` / `ImportPoHBlock` apply the canonical kernel inside the
  committed-set transaction;
- after commit, local recovery advances receipt → projection → dispatch outbox,
  and a selected body omitted from that committed set is released only through
  `releaseEscrowSelectedOmissionV2`.

HTTP (`HACKME_ESCROW_OPEN_V2_HTTP=1`) and coordinator dispatch
(`HACKME_ESCROW_OPEN_V2_DISPATCH=1`) stay off by default. Admission is refused
until the next block is at/above both the v2 height and the economy-in-block
height, and until the dispatch worker is enabled, so funds are not reserved
before inclusion and launch are possible. Admit, status and cancel require a
nonce proof bound to the exact owner, method, path and, for admit, the body
fingerprint. A legacy orders-pool proof is not enough. Pending HTTP responses
never report a spendable escrow before dispatch ACK. Dispatch registers the
coordinator campaign as `planned` under the exact pending owner and the stable
dispatch key, ACKs locally, then starts the campaign. The coordinator accepts
a retry only for the same key. Live v1 prepaid spends and the prepaid budget
check see only the unreserved balance; projection still debits the hold that
admission reserved. An accepted v2 receipt blocks the legacy unstarted
rollback and the orphan sweeper. A selected body that no longer fits the block
budget does not halt production; the committed omission is released after the
block. A committed block is not rolled back if local recovery fails; recovery
retries on the next block, import, dispatch tick or startup. Legacy inventory
(`InventoryLegacyFuzzEscrow`) and the drain plan (`PlanLegacyFuzzEscrowDrain`)
are read-only: they list still-locked rows (`open` or `bounty_paid`) without
an accepted v2 receipt. Hunt leftover after a finding stays `bounty_paid`
until close. Running campaigns stay `hold_until_idle`. Only a completed or cancelled
campaign is named `close_unpaid_remainder`. They never close, refund, or
reverse those rows. Admin GET of that plan stays available while v2 client
HTTP is off. Open-v2 inventory and `PlanOpenFuzzEscrowV2Drain` use the same
locked-status rule. A completed or cancelled campaign whose escrow is still
locked retries the unpaid-remainder close on a later finalize/cancel.

Hub and witness run the gated binary with operator height `645000`.
The live tip is already past that height. Admit no longer returns
`escrow_v2_inactive`. The first live local Dig open was included at block
645138, projected, and launched; the witness replayed the same block hash and
receipt. The proof campaign was then cancelled, and the unpaid-remainder close
landed at block 645140 on both hub and witness. A later live pool Dig open was
included at block 645187, registered on the coordinator only after launch, and
replayed on the witness. A later pool Dig open that omitted `dig_package` was
included at block 645303, launched on the coordinator, replayed on the witness,
and closed. A 2026-12-19 read-only check at tip 647994 found no remaining
`hold_until_idle` Hunt escrow: the two previously noted older Hunt rows were
completed and closed, and the only open escrow was the running Hunt
`hunt-bootstrap-mxml-20261219t141156z`. A 2026-12-20 read-only check at hub tip
650160 found the previously unacked cancelled dispatch
`v2-live-pool-recheck-20261218t1803z` acked and launched, with no pending hub
outbox rows. Hub and follower receipts and open escrow matched; three Hunt
campaigns were open. The follower does not keep the hub dispatch outbox. A
binary that cannot replay `fuzz_escrow_open_v2` is not a safe rollback. The
replay harness now drives the registered dispatcher through append and import,
and a committed height-keyed omission releases reservations. A recovery scan
still retains a selection that has no committed omission proof. This is not a
claim that escrow v2 is complete. Pool miner long-payout shipped later as its
own patch and does not close this stage.

## Activation gates outside the escrow kind itself

Before claiming the escrow/orders v2 migration “complete” or activating the new
kind in production:

- The separate **[long-address end-to-end gate](long-address-e2e-gate.md)**
  closed on 2026-12-18 (orders + exchange + compatibility + full-hash tests +
  rollout). Do not mix address work into the escrow-kind registration patch.
- Dig/Hunt/security-audit creates stay on legacy `OpenFuzzEscrow` while the
  next block is below the configured activation height. Live hub and witness
  set `HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT=645000`, and the live tip is already past it. Once the next block is at/above both the v2
  height and the economy-in-block height, those creates refuse the legacy
  prebook, keep a `pending_escrow` campaign row, reserve a queued v2 open, and
  return `pending`/`spendable:false` with `escrow: null`. Projection adopts
  that pending row only after an accepted receipt. Cancel of a queued pending
  reservation releases the hold and does not use the legacy refund path.
  Local campaigns launch without a coordinator; pool campaigns still register
  after inclusion. A pool Hunt create keeps the local harness and does not
  upload it to the coordinator until that post-inclusion dispatch. A pool Dig
  create seals `dig_package` before the pending return, and dispatch fills a
  missing package on an older included row before coordinator register. Pool
  register claims the customer SKU price and stamps
  `budget_hmc_price`, then persists the coordinator owner secret from the first
  planned register. A rejected or omitted open cancels the `pending_escrow`
  campaign after reservations are released. SUP audit discount verifies the
  owner-signed burn at create, stores it on the pending config, and submits
  `service_burn_v1` only after the v2 open is included. Hunt local run refuses
  `pending_escrow` and `awaiting_launch`, and also while a v2 dispatch is
  acknowledged but not yet launched. Autorunners skip that same launch-incomplete
  window. Escrow GET returns the live open row
  after inclusion so the coordinator probe can settle; campaign GET stays
  pending and not spendable until dispatch launch. CLI/action clients keep the
  campaign id and report token from a pending create and treat the response as
  not spendable. HTTP admit checks the live order-fee schedule, strips unsigned
  hub-only work keys, and collapses a long prepaid Owner-Ref to the short
  prepaid key after the proof.
  A local rehearsal covers Dig pending → inclusion → local launch, and a legacy
  unpaid-remainder close that empties the drain plan without a second refund.
- Hub, coordinator and witness must run the same gated binary. Drain rehearsal
  holds running campaigns and closes only idle leftovers by the unpaid-remainder
  path. HTTP and dispatch are enabled only after that rehearsal. The operator
  activation height is an env choice on hub and witness. The first v2 block has
  already been produced, so a binary that cannot replay `fuzz_escrow_open_v2`
  is not a safe rollback.
- Miner long-payout stays outside this escrow-kind activation. It later shipped
  as its own patch: settlement pays the locked long or short address exactly,
  and workers still default to the short form. Pool coordinator→campaign E2E for
  long-address identity is also outside this escrow-kind activation.
