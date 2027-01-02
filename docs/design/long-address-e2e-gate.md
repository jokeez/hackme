# Long-address end-to-end — activation gate

Status: **long-address E2E is not complete.** A 2026-12-18 identity-fix rollout
and smoke are recorded below. The live 2026-12-22 treasury orders+exchange path
was re-proven only in part. The 2026-12-27 pass re-proved the live orders/pool
path. The 2026-12-30 exchange re-prove did not move funds and is not a closed
gate. The published `0.1.1` wallet fetched the live long challenge over
HTTP/1.1 and signed it. Escrow/orders v2 kind activation stays a separate stage.
Open-v2 height `645000` is live. Close/settle/reopen v2 is live from height
`655311`. This gate is not a claim that escrow v2 is complete.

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
  - Challenge long form (#26), Verifier full-hash bind (#27), withdraw own-long
    + exact deposit-long + pre-rotation master (#28).
- **Wallet / desk:** HackMe #261 exchange-login bridge prefers long challenge +
  accepts 16|64 in the signed message. Demo #20 Connect auth uses long; #21
  withdraw self-check uses `accountIdentityHmc` (not `slice(0,20)`); #22
  walletLogin binds the local pubkey. Dashboard miner lookup no longer aliases
  long→short (#264).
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
- **Rollout (2026-12-18):**
  - Exchange API `bce6acf` (includes #28) on origin; health matching/ledger ok.
  - Desk SPA `boot-Bdod5isH-6dc370ef.js` (demo `16ba06d`, includes #22).
  - Hub node `e4d3dd70fb24` / `0.1.0-rc20` (includes #260/#261/#264).
- **Post-deploy smoke:**
  - Signed long and short login land on the same legacy-16 session; challenge
    embeds the presented long form; forged long (same 16-hex prefix, wrong tail)
    is refused.
  - After long login, `/balances` and HMC `/deposit/address` match the short
    login of the same key.
  - Desk Connect on the live SPA opened a session without manual truncation.
  - Explorer: short treasury keeps its balance; a prefix-sharing long form is a
    distinct account with balance 0. Pool `by-wallet` hits the short payout and
    misses the forged long.
- **Out of this gate:** pool coordinator→campaign E2E. Pool miner payouts later
  accepted an owned long or short form as the exact settlement address; workers
  still send the short form unless `HACKME_MINER_ADDRESS_FORM=long`. Escrow v2
  kind activation is a separate operator height (`645000` on live hub and
  witness; the live tip is already past it) and is not claimed complete here.
- **Isolated local coordinator path (2026-12-21):**
  `orders_pool_coordinator_long_address_e2e_test.go` runs a loopback hub and a
  temp coordinator. A long Owner-Ref dig registers the campaign, hub and
  coordinator keep the short prepaid key, escrow payer is that short key and
  debit is the treasury, a prefix-only long ref is refused, cancel refunds the
  shared prepaid ledger, and short and long on-chain accounts stay distinct.
  Open/close v2 heights stay unset.
- **Live treasury E2E (2026-12-22):**
  `scripts/tests/pool_coordinator_long_address_e2e.sh` funded a distinct long
  account from treasury, confirmed with the long Owner-Ref, refused a forged
  prefix, registered the campaign on the short prepaid key, picked up work,
  cancelled, and refunded prepaid. Short chain balance stayed 0. Live exchange
  login with short and long landed on the same legacy-16 session; a forged long
  was refused; HMC deposit to the long deposit form credited that same balance;
  a long-login limit sell was placed and cancelled; withdraw to an external long
  destination completed on-chain. Live Postgres: 299 legacy-16 accounts, 0
  long-form rows, 0 prefix splits. Desk Connect opened a session and showed both
  deposit forms. The published `0.1.0` wallet binary still fetches the exchange
  challenge with Go HTTP/2; from this workstation that fetch stalled and
  `POST /api/exchange-login/approve` returned `exchange_unreachable`. HTTP/1.1
  challenge answers. `0.1.1` ships that HTTP/1.1 client. The downloaded
  `hackme_0.1.1_linux.tar.gz` (`74148e7a…`) started as version `0.1.1` commit
  `f3d6555b7913`, signed the live long challenge, and returned a long-address
  login fragment. The published `0.1.0` archives keep their original hashes.
- **Live treasury orders re-prove (2026-12-27):** the same pool script funded a
  distinct long account from treasury, confirmed with the long Owner-Ref, refused
  a forged prefix, registered Dig `campaign-pool-long-e2e-20261227t162644z` on
  the short prepaid key, picked up 64/64 runs, and refunded unused prepaid to
  that short key after close. Short chain balance stayed 0. Hub and witness
  escrow closed to payer `HMC-407fe66c06da36f0` with debit treasury. The first
  cancel raced campaign completion (`escrow_close_pending`); retry closed it.
  Exchange login/deposit/trade/withdraw was not re-run in this pass. This is
  still not a claim that escrow/orders v2 is complete.
- **Orders Fund debit (this slice):** Fund Orders can debit the long account
  when that account alone covers amount+fee. Confirm binds the concrete debit
  to this key's legacy or long form and refuses a prefix-sharing long from.
  Prepaid collapse stays limited to the local prepaid key. Local Orders
  spendable stays on the primary wallet row; the long and legacy chain
  accounts stay distinct. Exchange login/deposit/trade/withdraw is still
  outside this slice. This is not a claim that the long-address E2E gate
  is closed.
- **Exchange long-address re-prove (2026-12-30, separate from escrow):** lab `TestLongLogin_FundedDepositPlaceCancelWithdraw` still credits a long deposit onto the same legacy-16 balance, places and cancels, and withdraws to an external long destination. Live `/desk-api` throwaway short and long login landed on the same legacy-16 session with the same zero HMC balance and the same short/long deposit forms. A forged long with the same 16-hex prefix was refused `401 bad_signature`. Unauthenticated orders and withdrawals stayed 401. A zero-balance long-login place failed closed on the live price band. The live desk showed the short deposit form and the credited long form on the same session. This pass did not move customer or treasury funds, and it did not re-run a live funded deposit, trade, or 2FA withdraw. The 2026-12-22 treasury exchange money path remains the last live funded circle. This is not a claim that the long-address E2E gate is closed, and it is not mixed with escrow v2.
- **Pool-order debit (this slice):** a self-serve pool order can debit the
  long account when that account alone covers price+fee. The claim names
  that same concrete debit, and the hub refunds that account. Local
  `owner_ref` stays the legacy wallet key. Prepaid collapse stays limited
  to the local prepaid key. Exchange login/deposit/trade/withdraw is still
  outside this slice. This is not a claim that the long-address E2E gate
  is closed.
- **Hub pool-order refund debit (this slice):** a customer-funded pool refund
  can debit the hub long account when that account alone covers amount+fee.
  Memo and paid-unit scans look at both hub accounts. Long and legacy hub
  balances are never added. The advertised pay-to address stays the legacy
  form; `address_long` names the distinct long account. Exchange
  login/deposit/trade/withdraw is still outside this slice. This is not a
  claim that the long-address E2E gate is closed.
- **Pool-order hub pay-to (this slice):** a self-serve pool order pays the
  advertised hub `address_long` when long addresses are active. Recovery still
  finds a payment to either hub form. Local `owner_ref` stays the legacy wallet
  key. Prepaid collapse stays limited to the local prepaid key. Exchange
  login/deposit/trade/withdraw is still outside this slice. This is not a
  claim that the long-address E2E gate is closed.
- **Self-funded escrow debit (this slice):** a self-funded Dig/Hunt open
  can debit the long account when that account alone covers the priced
  budget. Close refunds that stored debit. Reopen re-locks the same stored
  account and does not spend the distinct short wallet row. Tenant prepaid
  still collapses long→short only for the local prepaid key. Exchange
  login/deposit/trade/withdraw is still outside this slice. This is not a
  claim that the long-address E2E gate is closed.

- **Isolated local harness:** `scripts/tests/long_address_local_e2e.sh` runs real
  node, coordinator and exchange-api binaries on a throwaway chain with generated
  keys, and drives the desk SPA in Chromium when that checkout is present. It covers
  both address forms and prefix-only forgeries across prepaid Orders, desktop Fund
  Orders, per-order pool escrow with on-chain refund, and exchange
  login/deposit/credit/place/cancel/2FA withdraw. Initial balances are a fixture,
  escrow v2 heights stay unset, and no worker executes campaigns. This is local
  evidence only and does not close the gate.

## Why this was a separate gate

- The chain accepts both `HMC-`+16 hex (legacy) and `HMC-`+64 hex (long). They are
  **distinct on-chain accounts** for the same key; balances must not be merged by
  truncating the long form.
- Orders prepaid maps long → short for the **local prepaid ledger key**
  (`OrdersPrepaidNormalizeAddr`). Accepting a long string in a field does not mean
  independent long-address prepaid identity.
- Exchange session IDs stay legacy-16. Partial handlers were not enough: wallet →
  orders/exchange → withdraw had to be proven for both forms, with a full pubkey
  hash bind.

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

The 2026-12-18 rollout and post-deploy smoke are recorded here. The 2026-12-22
live treasury run re-proved the orders and exchange money path only in part:
the orders/pool campaign and the funded exchange circle ran that day, and later
slices still change long debit and refund handling. The shipped `0.1.1` wallet
passed the remaining HTTP/1.1 login check. The 2026-12-27 run re-proved the live
orders/pool long-address path on hub `0.1.1` and did not re-run exchange
login/deposit/trade/withdraw. The 2026-12-30 exchange re-prove did not move
funds and is not a closed gate. Keep the required stage list above as the
regression bar if address handling changes again. Long-address E2E is not
complete. This is not a claim that escrow v2 is complete.

## Product preference

Prefer long as the primary form for **new** on-chain operations; keep short for
compatibility. The internal exchange account ID need not be the long address, but
users must be able to use the exchange with a long address without manual
truncation or switching to the legacy form.

## Separation from escrow v2 kind activation

Do not change historical replay for this gate. Do not fold address migration into
the same PR that registers or activates `fuzz_escrow_open_v2`.
