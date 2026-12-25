# Pool sibling audit — 26 December 2026

Follow-up review of the surfaces already covered by the 25 December bounty passes. Live hub and coordinator at review time were commit `d1cbba63`, version `0.1.1`. This note records confirmed leftovers, the fix in this tree, and residual risk. It does not include reproduction steps or exploit payloads.

Escrow v2 activation and long-address end-to-end migration stay outside this pass. Historical committed bodies are not rewritten.

## Ship check

`origin/main` and the live hub status commit are both `d1cbba63`. The first accepted batch is on `99cd45dd`. The second accepted batch is on `d1cbba63`. Public hub `/api/work/stats`, `/api/network/stats`, `/api/global/metrics`, and `/api/settlement/canonical.json` still return `pseudonym_v1` worker keys, blank rig IPs, and no payout fields.

The hall of fame lists the private reporter from the 25 December mail at 0 HMC. No payout address arrived in that mail, so the treasury payment stays unsent.

## Public coordinator stats

Hub `/api/work/stats` already strips operator and claim-path fields, including `last_signed_miner_address` and `target_mod`. The coordinator front is published separately at `/pool/coordinator/api/work/stats` and on the coordinator port. Unauthenticated callers of that front still received `last_signed_miner_address`, `target_mod`, `next_nonce`, and the lease and ban knobs that the hub already hides.

`last_signed_miner_address` is a payout identifier. A caller who did not already know an address could take it from this route and then query public `by-wallet`. The public site already treats coordinator `target_mod` as redacted and falls back to hashrate.

Fix: after public enrichment, unauthenticated coordinator `/api/work/stats` deletes the same sensitive keys the hub deletes. `details=1` with the admin token is unchanged, so settlement and the operator dashboard still see the signer and the live modulus. A regression test checks that the public strip keeps board hashrate and drops the signer, modulus, and next nonce.

This change ships with the coordinator binary. Until that restart, the live coordinator front still returns those fields.

## Guided corpus snapshot

`POST /api/fuzz/work/corpus_snapshot` returns the frozen guided corpus for a leased work item. The handler required the shared worker token and a declared `worker_id`. The store check required `status='leased'` and a matching `lease_owner`. It did not require `lease_until` to still be in the future, and it did not apply the client-IP bind that `corpus_delta`, catalog seed pull, and catalog publish already use.

An expired row can stay `leased` until the reclaim sweep. Campaign ids are on the public campaign list. Worker ids are miner-chosen. A holder of the shared worker token who can name the lease owner could read another campaign's guided corpus, including after the lease clock had expired.

Fix: the snapshot lookup now requires the lease owner and a `lease_until` that has not passed. The handler rejects a caller whose IP differs from the worker's recorded client IP, the same rule as the other corpus routes. The owner regression test now also expires the lease and expects the snapshot to fail.

This change ships with the coordinator binary.

## Public routes rechecked

Unauthenticated probes of campaign detail, pulse, gate, crashes, corpus, report, and proof returned 401 or 403. Coordinator progress, findings, and settle outbox stayed closed without a token. Public campaign list, pool stats, and miningboard feeds did not carry payout addresses or raw worker ids. Hub `/api/status` still publishes the node address, the developer-fee address, and the orders escrow address. Those are public chain identifiers, not a new worker leak. Loopback settlement on the hub host still shows the operator view; the public HTTPS settlement route stays pseudonymized.

## Campaign list fleet capacity

Anonymous `/api/fuzz/pool/stats` already omits `fleet_capacity`. Anonymous `/api/fuzz/pool/campaigns/list` still attached the same object: hybrid and dig worker counts, fleet hashrate, and shard ETA inputs. The public marketplace page read that object from the list.

Fix: the campaign list and the authenticated progress route attach `fleet_capacity` only for the admin or worker read token. Campaign ETA annotation stays on the public list. A regression test checks the anonymous list and the admin list.

## Expired fuzz lease submit

Fuzz submit completed a row when `status='leased'` and `lease_owner` matched. It did not require `lease_until` to still be in the future. An expired lease could stay `leased` until the reclaim sweep, and a late submit from that owner could still finish the shard.

Fix: the completing update requires `lease_until` at or after the submit time. An expired owner submit returns a lease-expired error and leaves the row leased.

## Native work and campaign completion

Progress counted only native-queue rows in `pending`. A job already `running` disappeared from `native_pending`. The progress read then marked a budget-done campaign `completed` when no shard was leased, including while native repro was still open. Hub escrow close treated a failed progress fetch as “no native work” and could finish the close. The auth-empty settle path checked leases and then returned without the native check.

Fix: `native_pending` counts queue rows in `pending` or `running`, plus work items stamped `native_pending`. Progress and recompute keep the campaign running while that count is open. Hub close refuses when progress cannot be read or native work remains, including the auth-empty settle path.

## Corpus caller IP

Corpus routes bind a leased read to the worker’s recorded client IP. When that IP was known and the caller IP was empty, the check allowed the call.

Fix: a recorded owner IP rejects an empty caller IP. A worker with no recorded IP yet is still allowed, so the first claim can establish the bind.

## Residual risk

- Unsigned claims from the recorded client IP still work, so a caller who shares that egress can spend the claim bucket until the miner signs claims. Requiring signatures on every claim would strand miners still running an older published worker.
- `by-wallet` still links an online pseudonym to a payout address the caller already knows. Closing that link would break the dashboard lookup. The coordinator stats leak above is what currently hands out an address the caller did not already have.
- Fuzz submit still accepts a hybrid signature over the legacy canonical bytes when the current bytes fail. The legacy bytes omit duration and edge counts. The fallback exists so workers from the previous release can submit during upgrade. A signature still requires the miner key. Duration and edges are not bound for those older signatures.
- The claim-nonce replay set is in memory. A coordinator restart clears it. A captured signed claim remains bounded by the fifteen-minute nonce window.
- Catalog publish still writes a small unproven slice into free cache slots. Eviction of older units is already stopped.
- P2P hostname peers are not covered by the `/24` cap.

## Named fleet, local only

The named display fleet is not part of the public tree and was not pushed. After the claim-possession change, those workers kept signing submits and stopped signing claims. The coordinator then rejected claims whose recorded client IP did not match. Local `minersign` and `workerfuzz` binaries predated claim signing.

Local repair: the bash worker loop signs PoH claims, `minersign` gained a claim mode, `workerfuzz` was rebuilt so fuzz claims carry `claim_nonce`, seed and env files are mode 0600, and the seed directory is 0700. Unit secrets now load from an EnvironmentFile instead of the systemd Environment block. The 29 named units were restarted. `worker-kapa-pc` was left running. After the restart the named logs showed successful submits and no `claim_signature_required`.

## Verification

`go test` covered claim canonical bytes, public coordinator stats redaction, corpus snapshot owner and expiry, and the existing catalog lease checks. Live public hub stats stayed redacted. The named fleet restart was checked from worker logs and from the public online rig count.
