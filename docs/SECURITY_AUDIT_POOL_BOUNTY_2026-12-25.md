# Pool, marketplace, and settlement audit — 25 December 2026

Private reports reviewed against commit `d276e81d` and the production hub. This note records the root cause, the architectural fix, and the residual risk. It does not include reproduction steps or exploit payloads.

Scope: coordinator claim/submit/fleet export, public worker surfaces, fuzz marketplace and corpus, transfer mempool, P2P discovery, and sealed-report routes. Escrow v2 activation and long-address end-to-end migration are outside this pass.

## Settlement identity

Fleet export folds `-gpuN` rows onto one settler id. The settler watermark is keyed by that exported id. Fold order previously put the bare base first and then siblings lexicographically. An earlier-sorting sibling with a different payout address and a small unpaid balance could take the folded slot and eject the member that already held the fleet lifetime accrual. The ejected row kept the full unpaid units under a settler id with a zero watermark, so HMC and SUP could be paid again.

Fix: the lifetime member, measured by unpaid units, folds before other siblings. A later earlier-sorting sibling exports under its own id. The bare base still sorts first so a zero-accrual decoy is not merged after the lifetime member. Existing bare-base decoy tests stay in place, and a sibling-owner regression covers the new order.

Blocked bare-base submits previously updated the share-price EMA and charged the UTC-day pool budget before the credit guard dropped the payout. The charge was persisted and was not refunded. Observe and budget now run only when the fleet-base credit will actually be kept.

## Claim possession

Claim checked the presented public key against the payout lock and did not require a signature. A holder of the shared worker token could spend another worker's claim-rate bucket. Public `/api/chain` exposes miner public keys, so the key alone was not proof of possession.

Fix: updated workers sign a canonical claim payload that binds worker id, batch, nonce, and lane (`poh` or `fuzz`). The coordinator verifies Ed25519, rejects stale nonces outside a short window, and rejects nonce replay. A batch claim is verified against the same clamped limit the handler leases (`1..MaxBatchClaimSubmit`), which is the limit the updated worker signs. Unsigned claims remain available for miners that have not yet updated, but only from the client IP already recorded for that worker. An unsigned claim does not stamp `LastClientIP`, so a foreign caller cannot bind the victim id to the attacker IP. The peer registry is persisted, so after restart a PoH claim, a fuzz claim, and a corpus write all seed the recorded IP from that registry when the in-memory IP is empty. The registry stores the trusted client IP, not the reverse-proxy hop. A persisted loopback address is ignored for that bind, and a live heartbeat may replace a loopback row with the real client IP. Signed claims stamp the IP only after the claim succeeds.

Corpus, catalog seed pull, and catalog publish were bound only by the shared token, a public worker id, and `status=leased`. An expired lease that had not yet been reclaimed still passed. Those routes now require `lease_until` in the future, and a caller whose IP differs from the worker's recorded client IP is rejected.

## Public worker surfaces

Public worker stats already re-key ids to `pseudonym_v1`. Three other public surfaces did not:

- Network stats published raw `worker_id` and rig name. Public responses now use the same pseudonym and still strip IPs and synthetic top-miner labels. The public payload sets `workers_keys=pseudonym_v1`. The hub node fetches coordinator network stats and redacts again for public callers; that second pass keeps an already re-keyed id, so the board is not hashed twice.
- Canonical settlement published raw worker ids and settled amounts. Public responses now re-key to `pseudonym_v1` and set `workers_keys`. Desktop merge remaps a pseudonym back to the local raw id before applying settled amounts, so a public poll cannot create a second settlement row.
- `by-wallet` returned workers for a payout address with no offline cutoff. It now applies the same public offline filter as the worker board. An online worker for that address is still returned under the pseudonym, because the dashboard miner lookup uses this route. The payout address itself remains a public ledger identifier.

`push_work` trusted a declared worker id and added client `shares_accepted`. A live rig is now bound to the trusted client IP that registered it. A different peer cannot rewrite name, hashrate, or shares while that rig is still heartbeating. Client share totals are ignored; only the coordinator's verified share flag increments the counter. Hashrate is capped.

## Found-rate audit

A found reported after the tip moved was dropped for minting, share pay continued under the existing tip-race rule, and the dropped hit was still credited as a reported block. That credit is removed. A stale found no longer counts as audit evidence.

## Marketplace and Dig pricing

The public campaign list used one cache slot and stored whatever `limit` the first caller asked for. A `limit=1` response could hide later campaigns for the cache TTL. The cache now stores the full public window and slices to the caller's limit on the way out.

Progress accepted the shared worker token and returned the customer title plus finding counters that the public list already hid. Non-owner progress now returns the marketplace title and omits findings, findings totals, and failed checks. Owner progress is unchanged.

Marketplace per-shard price used `config.budget_shards` when that field was at least 8. A customer could advertise a price the escrow would not pay. The public quote now uses `budget_runs`. Publish clamps `budget_shards` to `budget_runs` so Hunt pay cannot be inflated by a planted shard count, and strips client `exec_per_unit`.

Scan is sold at one check per unit. Pool exec now clamps an explicit Scan tier or `dig_package=scan` to that default before the hub cap. Deep and Audit keep their configured exec, still subject to the hub cap. A missing `depth_tier` is not treated as Scan, because that default previously collapsed unrelated campaigns.

## Corpus and catalog cache

Catalog publish wrote unproven lease seeds into the shared libFuzzer cache and evicted the oldest units at the 384-file cap. Publish now refuses eviction, so a full cache keeps the units already there, and one publish may add at most 16 new units. Proven corpus export still evicts when the cache is full.

## Reports, gate, and baseline

The proof-bundle route returned raw campaign config, description, summary, and findings for a campaign whose report route already applied the customer seal. Proof-bundle now runs the same seal redaction.

The CI gate compared crash counters and optional run floors, and default `min_runs_done=0` could pass a campaign with no verified runs. The gate now fails closed on report verdicts `incomplete`, `cancelled`, `warn_pool_findings`, and `sync_failed`, and fails when `runs_done` is zero.

Baseline diff loaded `config.base_campaign_id` with no owner check, so one customer's report could include another customer's finding titles. The base campaign must now belong to the same owner. An empty owner on either side is refused.

## Mempool and P2P

A pending transfer blocked the same sender nonce even when the replacement paid a higher fee. A victim stuck behind a crowded fee-ordered window had no bump path. The same sender and nonce may now replace a pending transfer only with a strictly higher fee. An equal or lower fee still conflicts. The replaced row is marked `replaced` so the new hash can enter the pool. Submit holds the service lock across that swap. If the replacement insert fails, the previous pending row is restored so the sender is not left with no live transfer for that nonce.

Discovered P2P peers had a global cap and no per-prefix cap. Discovery remains off by default on the hub. When discovery is on, learned peers are capped at 16 per IPv4 `/24` or IPv6 `/64`, including already listed peers in that prefix.

## Residual risk

- Unsigned claims from the recorded client IP still work, so a caller who shares that egress can still spend the bucket until the miner signs claims. Requiring signatures globally would strand miners still running the published worker build.
- `by-wallet` still links an online pseudonym to a payout address the caller already knows. Closing that link would break the dashboard lookup.
- Catalog publish still writes a small unproven slice into free cache slots. Eviction of older units is what this pass stops.
- P2P hostname peers are not covered by the `/24` cap; handshake ingress checks remain the control for names.
- Found-audit live mode on the hub was `log` at review time, so the stale-found credit was not withholding pay. The credit bug is fixed regardless of mode.
- Settler watermarks remain keyed by export id. The fold-order fix keeps the lifetime export id stable; it does not re-key watermarks by payout address.

## Verification

Regression tests added in this pass cover claim signature and foreign-IP rejection, registry IP bind for claims and corpus after restart, public progress redaction, Scan exec clamp, P2P prefix cap, canonical pseudonym remap, baseline owner refusal, higher-fee nonce replacement, equal-fee conflict, double redaction of network stats, and the earlier-sibling fold order. Existing fleet-fold, gate-window, and transfer tests were re-run with those packages.

Old desktop nodes that fetch public canonical settlement without the pseudonym remap will not match raw local worker ids until those nodes are updated. The hub node in this commit remaps before merge. Public settlement amounts stay visible under the pseudonym; payout address and tx hash stay on the operator view.
