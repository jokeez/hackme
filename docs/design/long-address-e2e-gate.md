# Long-address end-to-end — activation gate

Status: **required before claiming escrow/orders v2 migration complete**. Not
implemented as a single patch with escrow-kind registration. Separate PRs only.

Progress:

- **Orders:** closed in hackme #260 (prepaid, owner proof v1/v2, pool-escrow
  claim identity, full-hash bind). Pool coordinator→campaign E2E is still out of
  that PR’s scope.
- **Exchange API:**
  - Same-account matrix in #23 (login→credit→place/cancel→withdraw; forged long
    login refused via full-hash bind).
  - Read-only account-split audit script in #24
    (`scripts/audit_hmc_address_compat.go`).
  - P0 fail-closed in #25: admin credit/debit/hold/transfer and `EnsureAccount`
    refuse raw long forms (no `AccountIdentity` forge onto a victim); fee sweep
    accepts long HMC destinations via `NormalizeDestination`.
  - Auth challenge embeds the requested long form in-message (#26) while session
    account stays legacy-16.
- **Wallet / desk:** HackMe #261 exchange-login bridge prefers long challenge +
  accepts 16|64 in the signed message. Demo #20 Connect auth uses long; #21
  withdraw self-check uses `accountIdentityHmc` (not `slice(0,20)`).
- **Compatibility audit:**
  - Lab SQLite (`data/exchange.db`) clean — 29 unique legacy-16 accounts, no
    long-form rows, no prefix splits.
  - Live exchange Postgres (read-only, 2026-12-18): **287** unique legacy-16
    accounts, **0** long-form rows, **0** prefix splits, **0** bad formats.
    Balances: 158 rows, no negative / over-reserved. History present
    (`client_orders` / `fills` / `ledger_entries` non-empty; 63 open orders).
    `auth_pubkey` bound on 73 accounts, unbound on 214 (never logged in since
    key-bind column — not a split). Deposit rows 156, none stored as long.
    No auto-merge of balances.
- **Still open before gate close:** coordinated rollout of current API / SPA /
  wallet-bridge versions, then a post-deploy smoke of wallet → frontend → API.
  Production still runs pre-long-address builds (API/node ~2026-12-13, SPA
  ~2026-12-02). Escrow v2 kind activation remains blocked until this gate
  closes.

## Why this is not “already done”

- The chain accepts both `HMC-`+16 hex (legacy) and `HMC-`+64 hex (long). They are
  **distinct on-chain accounts** for the same key; balances must not be merged by
  truncating the long form.
- Orders prepaid maps long → short for the **local prepaid ledger key**
  (`OrdersPrepaidNormalizeAddr`). Accepting a long string in a field does not mean
  independent long-address prepaid identity.
- The exchange can map a long login onto an existing account and check a full
  pubkey hash in places, but many paths and messages remain legacy-16. Partial
  handlers ≠ proven wallet → orders/exchange → withdraw.

## Required checks

1. **Orders:** funding, owner proof, prepaid, admission, cancel, refund with a
   long address. Explicitly separate *owner identity* from the *concrete on-chain
   account* being funded or refunded.
2. **Exchange:** login/signature, deposit, credit, place/cancel order, withdraw —
   backend, frontend, and wallet. Entering with the other format must not create a
   second exchange balance by accident.
3. **Compatibility:** preserve existing accounts, balances, orders, and history.
   No manual relocation of client funds.
4. **Tests for both formats:** long must bind the **entire** pubkey hash, not only
   the first 16 hex characters.
5. Fixes in focused PRs, then a coordinated rollout.

## Product preference

Prefer long as the primary form for **new** on-chain operations; keep short for
compatibility. The internal exchange account ID need not be the long address, but
users must be able to use the exchange with a long address without manual
truncation or switching to the legacy form.

## Separation from escrow v2 kind activation

Do not change historical replay for this gate. Do not fold address migration into
the same PR that registers or activates `fuzz_escrow_open_v2`.
