# Long-address end-to-end — activation gate

Status: **long-address E2E is not complete.** A 2026-12-18 identity-fix rollout
and smoke are recorded below. The live 2026-12-22 treasury orders+exchange path
was re-proven only in part. The 2026-12-27 pass re-proved the live orders/pool
path. The 2026-12-30 exchange re-prove did not move funds and is not a closed
gate. The 2027-01-02 funded pass re-proved the live orders/pool script, wallet
Fund Orders from a long-only account, and the funded exchange circle. A later
2027-01-02 desktop pool-order pass paid from a long-only account after the
client stopped depending on public `/api/tx/by-nonce`. Hub claim still failed,
so a running campaign cancel was not observed. A later 2027-01-02 re-test
after #408 claimed a long-only pool order, started the campaign, and refunded
hub-admin cancel to the exact long account. The published `0.1.1` wallet
fetched the live long challenge over HTTP/1.1 and signed it. Escrow/orders v2
kind activation stays a separate stage. Open-v2 height `645000` is live.
Close/settle/reopen v2 is live from height `655311`. This gate is not a claim
that escrow v2 is complete.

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
- **Live funded long-address pass (2027-01-02, separate from escrow):** tested
  client `origin/main` `a5d47253c5116f8177b3c19423844da2281bc08f`. Live hub
  `0.1.1` commit `f3e40802dd70` (build `2027-01-01T08:17:28Z`). Desk SPA deploy
  meta `2027-01-02T06:09:22.571Z`. Exchange API origin `6a8a3e2b735a` (#34);
  desk origin `78845e712a3f`. Treasury start `2923477021332` units, end
  `2923447610332` units. All payouts were from `HMC-719006d93916ad52`.
  - Orders script `HACKME_ALLOW_LIVE_POOL_LONG_E2E=1`
    `scripts/tests/pool_coordinator_long_address_e2e.sh`: **PASS**. Top-up
    `557cc7e6dbabe18de562c913a9473991227ce4161b46e45181600025c4239ac4` credited
    long `HMC-444eeecafc6247ce1f71c1b93eac5d897fae9ff16ff7cee3cfa2af2daaee35a8`
    and left short `HMC-444eeecafc6247ce` at 0. Fund
    `af0790526a2341f7662f49bf9bc2cdd3f46c48a5617d2ef16f33dfaa9c50721f` debited
    that long account. Long Owner-Ref confirm credited prepaid 15. A forged
    prefix Owner-Ref was refused. Dig
    `campaign-pool-long-e2e-20270102t083609z` registered on the short prepaid
    key, picked up 54 runs, cancelled, and refunded prepaid to 14.725625. Hub
    and witness escrow closed to payer `HMC-444eeecafc6247ce` with debit
    treasury.
  - Wallet from the same `origin/main` tree, long-only funds: Fund Orders
    **PASS**. Top-up
    `4f25442dbb63e434a2df287178d188550dc8060e5eae6c70b2b7199fefa93dc1`.
    `POST /api/orders/fund`
    `b11839b330a6d7e17173815792eb8e50b888fec3478bb4f478e15ce49f1299e5` debited
    long `HMC-e826efe458202084f4f2324644a31870321899fdeb357c2ee08b043e1f74d503`
    and credited prepaid 15; short `HMC-e826efe458202084` stayed 0. Desktop
    `POST /api/orders/pool-order` **FAIL**: `502 payment_submit_failed`
    `canonical payment lookup failed`. Public
    `GET /api/tx/by-nonce` is nginx 403; hub loopback answers 200. No pool-order
    payment left the long account. Wallet Start Dig
    `campaign-audit-20270102t084230845925` spent prepaid, hub-side cancel
    refunded prepaid to 14.9, and short stayed 0. On-chain pool-order refund
    was not observed.
  - Exchange `/desk-api`: **PASS**. Fresh key short `HMC-9d94651486b73c59` and
    long `HMC-9d94651486b73c59b42dd8aca3e8a4e8a8ade14ceadae143c6d00e96288ff211`
    logged into the same legacy-16 session. Forged long refused `401
    bad_signature`. Top-ups
    `aab2b9da5b5effac13715dd0a3a767eb95ce8df13b25f20095e902e0bd52b119` and
    `850154a174f24d10622ae5695f4a26dbdf15b2f755f519c9094ececefad5e02c`. Deposits
    to the long deposit form
    `2d172a5f7f697fa272917a372c75cc8923f622b5e9c2400c56b13f2169e0da8d` and
    `902747b643484b7d3b68fd6b8be528918d762b5cc8f9383e704ed7c342b91b9e` credited
    one shared HMC balance. A first 0.02 HMC sell failed closed on
    `min_notional`. Limit sell `afc23a1c-c20c-4190-b154-5b512a4e3aa6` at price
    `910552` qty `131788191` was placed and cancelled inside the live band.
    TOTP enrolled. Withdraw without TOTP refused `401 2fa_required`. Withdraw
    `46482723-4043-4bd3-b420-ff6767bec6ca` paid
    `ca71debbcf598925612f21b4c9682c22909720d457bcd3fc4ab80435d33f7980` to dest
    long `HMC-d6978bf0b7d30bfe246af28178352a6d7ab03b15556b0ffed9d29a719722a8c4`;
    dest short stayed 0. Remaining exchange HMC withdrew as
    `d8510bcb9885fcc53f3b8143957ce0321f791c13fede3fab46170fb12fa476b3`. Short
    and long logins still showed one balance.
  - Sweep back to treasury: pool
    `ca2bf6f46bbacdb4252f8d1ee3d884d8d7e2ef7e6889bec5953851881d9e0fcb`, wallet
    `8a9fc3e9b22ce99fc03ed797ae80380c64c842178a2efc2f11a34c6a17e53b3c`, exchange
    `3ea12cd1287e4c7671f564d21dcf60d798f79cd56028ff8007cabd24a4e3ca6c`, dest
    `8fea47ec27213de9e7743a0685c0afba6584ae1df0d58841108ec01ec046896f`. Test
    short and long chain balances ended at 0. Hub prepaid leftovers stay on the
    throwaway owner keys (script 14.725625, wallet 14.9) because prepaid has no
    on-chain cash-out.
  - Still open: public `/api/tx/by-nonce` for desktop pool-order; published
    wallet release re-check; worker default address form
    (`HACKME_MINER_ADDRESS_FORM=long` is still opt-in); desk SPA Connect was
    not re-driven in this pass. Long-address E2E is not complete.
- **Live desktop pool-order pass (2027-01-02, after #404):** tested client
  `origin/main` `3ef69f777fcc1c388c672c15ec05b1fe92cb4ea1`. Live hub stayed
  `0.1.1` commit `b8551fa44120` after the desktop session-secret deploy; this
  slice is a desktop client lookup change and did not restart the hub. Public
  `GET /api/tx/by-nonce` remains nginx 403. Desktop lookup now uses already
  public `/api/tx/pool`, `/api/address/{addr}`, `/api/wallet/activity`, and
  `/api/tx/{hash}`. Treasury start `2923447655832` units. Top-up
  `e02204ca49923b9f41829cf6cbb384493dc058ba560c956bed5899f4c3aef33a` credited
  long `HMC-313ba29e50db72842e4d8b1a62f071c7a710da272f3d4ec1844154f502bdefd2`
  with 1.05 HMC and left short `HMC-313ba29e50db7284` at 0. Desktop
  `POST /api/orders/pool-order` paid
  `73e967b5bc83c9b96233569b15ebc956b24523b7012d7b9b025d55b906fff580` from that
  long account to hub long
  `HMC-dfc143732a1fc3bcd5baf2055ca6ef14788f8efaa017832978f95a203d0880f6`.
  The earlier `canonical payment lookup failed` 502 did not recur. Hub claim
  then failed `escrow_v2_pending_failed` / `chain: escrow intent identity
  conflict`. Campaign `campaign-pool-20270102t093349949686` was not created.
  Hub refund `a7dcd59865a4ef523ff72692a9821dea348b95c8b07b5424f064b5e3cf459753`
  returned 1 HMC to the exact long account. A second desktop pool-order paid
  `939e5956489ca963d266fa79822b21c1475095c69d3d290010194df8f2aec306` and the
  hub claim failed `insufficient_on_chain` (`available to start 0.1500 HMC`).
  Hub refund `39c4c9ce9d81a344efd832b0f19f2932974d38b76c9d01501fdeb3cb8b3b4bf1`
  again credited the exact long account. Sweep
  `56c4c8a8b6854098d1465b03c25d7c691cc9b5f3626544394f3bb739962d277f` returned
  leftover long funds to treasury. Short and long test balances ended at 0.
  Hub admin cancel of a running pool-order campaign was not exercised because
  claim never created the campaign. Long-address E2E is not complete.
- **Live desktop pool-order re-test (2027-01-02, after #408):** tested client
  `origin/main` `1bbd49a31b30febd20f8f81802b06793622e866e`. Live hub `0.1.1`
  commit `1bbd49a31b30` after the #408 deploy; rollback snapshot
  `/opt/hackme/releases/20270102T101529Z`. The earlier identity conflict was
  the hub long debit account versus the short wallet identity check, and the
  later `insufficient_on_chain` path used the local Orders 15 HMC auto-fund
  minimum on a chain-funded pool order. Treasury start `2923447700832` units,
  end `2923419710532` units. All payouts were from
  `HMC-719006d93916ad52`. Top-up
  `61250989d370d023cec67c5b18a798cc4448d9e50998e2ef344021d88868b5ef` credited
  long `HMC-db5dc86b74116a25262ac5ff7c0ee0e80dcf062095116e3b9f360d28f83bd4ae`
  with 1.05 HMC and left short `HMC-db5dc86b74116a25` at 0. Desktop
  `POST /api/orders/pool-order` paid
  `660357973fb68d301a723af64c704bbe7eda7a533246b76b3067c9fdb3814d6a` from that
  long account to hub long
  `HMC-dfc143732a1fc3bcd5baf2055ca6ef14788f8efaa017832978f95a203d0880f6`.
  Hub claim created `campaign-pool-20270102t101817379761` with owner_ref set
  to the exact long account. Escrow debit was the hub long account. The
  campaign reached `running` and then `completed` before hub-admin cancel
  could be issued. Close refund
  `469cdb405c8532d9ebbbe11346a4a3e8f3f00d726658db1473e54611fdbb8dd9` returned
  0.72 HMC to the exact long account. A second top-up
  `e4cde27a2d9b2466b08329830429a1d26f241e9d0d301eb93d33aa0cd0a49860` credited
  0.30 HMC to the same long account. Second desktop pool-order paid
  `eaa1c20df7c2769f351cc5fb71d8c9a3ed43064f7bdab5e1669d799c124544f9`. Hub
  claim created `campaign-pool-20270102t102255797132`. After escrow open the
  campaign was `awaiting_launch`; hub admin cancel then closed escrow with
  0 runs done. Cancel refund
  `589d3f82f199127a2fb517fb87e048b73638b70624a61630997ea9c1c7e33824` returned
  0.90 HMC to the exact long account. Sweep
  `e98d9b098b335ba1b4ae00ebbdb6a1d566212a3e20f1cfefbc3e6341144f1ac7` returned
  leftover long funds to treasury. Short and long test balances ended at 0.
  Still open: published wallet release re-check; worker default address form
  (`HACKME_MINER_ADDRESS_FORM=long` is still opt-in); desk SPA Connect was
  not re-driven in this pass. Long-address E2E is not complete.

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
funds and is not a closed gate. The 2027-01-02 funded pass re-proved the live
orders/pool script, wallet Fund Orders from a long-only account, hub-side
cancel refund of prepaid Dig, and the funded exchange circle. The later
2027-01-02 desktop pool-order pass paid from a long-only account without
opening public `/api/tx/by-nonce`. Hub claim still failed, and a running
campaign cancel/refund was not observed. The later 2027-01-02 re-test after
#408 claimed that long-only payment, started the campaign, and refunded
hub-admin cancel to the exact long account. Keep the required stage list
above as the regression bar if address handling changes again. Long-address
E2E is not complete. This is not a claim that escrow v2 is complete.

## Product preference

Prefer long as the primary form for **new** on-chain operations; keep short for
compatibility. The internal exchange account ID need not be the long address, but
users must be able to use the exchange with a long address without manual
truncation or switching to the legacy form.

## Separation from escrow v2 kind activation

Do not change historical replay for this gate. Do not fold address migration into
the same PR that registers or activates `fuzz_escrow_open_v2`.
