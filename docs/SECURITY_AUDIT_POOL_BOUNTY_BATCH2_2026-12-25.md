# Pool, settlement, and sandbox audit — second mail batch, 25 December 2026

Private reports reviewed against live commit `99cd45dd` and the production hub. This note records the root cause, the architectural fix, and the residual risk. It does not include reproduction steps or exploit payloads.

Scope: the 18 later reports from the same researcher. The earlier 19-report pass is already on `99cd45dd`. Escrow v2 activation and long-address end-to-end migration stay outside this pass. Historical committed bodies and historical v2 kernels are not rewritten.

Mail re-check: 37 threads from the researcher, each a single message. No follow-up and no payout address in the new batch.

## Public and tenant disclosure

GET `/api/tasks` treated any valid integrator token as a details credential. The list is not stamped with the issuing integrator, so one tenant token returned every other tenant's `payer_ref` and raw manifest. Details now require the admin secret. Integrator tokens can still create orders.

GET `/api/global/metrics` copied the local or coordinator network section without the public redactor that `/api/network/stats` already applies. After the work-rig merge, which turns typed rows into maps, a public caller now gets blank IPs, `pseudonym_v1` rig ids, and a null `top_miners` list. An admin caller with a configured token still sees the operator view. The live hub before this deploy published rig ids and `top_miners` on that route; IPs were already blank on the sampled response.

Crash briefs resolved sanitizer frame paths without containment. Absolute paths and `../` joins could quote an operator file outside the checkout. `resolve` and frame selection now keep only paths inside `SourceRoot`.

The Telegram operator bot followed redirects while sending `X-Hackme-Admin-Token`. The client now refuses redirects, matching the other admin-token clients.

## Marketplace fairness and corpus tenancy

Lease-churn force-complete used `now + stall >= started_at + budget`. The default stall is longer than a Scan budget, so a fresh short campaign was force-completable from birth. The time branch now waits until the budget has actually elapsed. The near-done tail of two unfinished shards is unchanged.

Publish `queue_depth` up to 10000 was accepted and inserted one autocommit row at a time. Publish strips that field. `EnsureWorkItems` ignores a depth above 128 and inserts the batch in one transaction.

Customer-tier claim round-robin counted campaign ids. One owner could split a minimum budget into many rows and take most fleet claims. The scheduler now round-robins owners, then campaigns of the chosen owner.

Corpus import and export trusted `config.owner_ref`. Registration now overwrites that field with the verified campaign owner, including Hunt publish. Import and export bind the namespace to the campaign owner row.

## Coordinator solvency and lease identity

Pool-day persistence wrote `accrued_hmc` from unordered goroutines with a plain overwrite. An older snapshot could land last, and a restart restored a lower accrued total. Writes now take a mutex and keep the greater accrued value and clip count, matching the SUP sibling.

Expired lease reuse reset the worker and expiry and left `OrderLease`, `IssuedAt`, and `IssuedAtMs` from the previous claim. A reused baseline lease could keep the WASM-order found-audit exemption, and wall-clock hashrate used a stale issue time. Reuse now clears the order flag and stamps a fresh issue time. The claim handler sets `OrderLease` again only when the current claim is orders-gated.

`pacedBoardGHS` replaced a tiny verified sample with a declared 0.1–0.8 GH/s card. A declared mid-desktop pace now lifts the card only when the verified sample is in the same neighbourhood. A declare far above the sample stays on the sample.

## P2P sync and token maps

Best-peer selection trusted self-reported height. Block fetch kept the raw peer JSON, including unknown-field padding, and staging stored that raw string before the later signature check. Fetch now drops a block above the wire cap, re-encodes the decoded block, and staging stores the re-encoded bytes. A peer whose window stages nothing is demoted for two minutes so the next hint can pick another healthy peer.

P2P token-failure and ban maps grew per source address with no cap. Failure insertion now prunes expired bans and resets the fail map at the same 4096-key ceiling used by `allowRate`.

## Settlement ACK, native bounty, and escrow reopen

Orders-publish settle ACK accepted a MAC whose key is held by the tenant. The coordinator now asks the hub `GET /api/fuzz/settle/applied` and refuses the ACK unless that event is already on the ledger. If the hub URL or the probe fails, the ACK fails closed.

A native-gated finding that was not yet confirmed left `settle_finding_status` empty, so finalize treated the campaign as clear and a later confirmation could enqueue against a closed escrow. Submit now stamps `native_pending`. Finalize refuses while that stamp or a pending native-queue row remains. Hub close drain also refuses while coordinator progress reports `native_pending`.

Close-v2 projection credited the full prepaid refund with no hold. Reopen-v2 could then re-lock the runs pool from custody after the tenant had spent that refund. Close projection still credits the refund, and it records a local prepaid reservation for the unpaid runs pool when the reservation table accepts the row. Reopen is not queued when the tenant prepaid balance cannot cover the re-lock. Reopen projection releases the reservation after the prepaid debit. The historical close and reopen kernels are unchanged.

## Order admission and committed-set selection

`SubmitOrderCreateV1` checked the current wallet and the hourly booked-task cap, and it ignored pending pool debits. Unknown manifest fields could pad an entry toward the 1 MiB cap. Admission now counts pending `order_create_v1` debit and prepaid for the same wallet. New committed manifests keep only the order schema and wasm fields. Bodies already in blocks are not rewritten.

`loadPendingEconomyTxs` read rank 0 first and stopped at 8 MiB, so a padded create backlog could hide settle and finalize rows. The loader now reads settlement and close ranks before creates. Producer truncation reserved half of the remaining budget for rank 1 and rank 2 after the transfer prefix, then filled rank 0, then any leftover later ranks. Apply order of the kept set stays rank order. Followers still apply the committed set and do not re-select.

## CheckSession and false findings

`snapshotModuleMemory` refused linear memory above 4 MiB. A supported guard with more than 64 initial pages then kept a nil memory, and every segment exec failed with a memory-write error. The coordinator recorded that infrastructure error as a finding, and `ClassifyWasmTrap` fell through to crash/high. The snapshot cap now matches the default 128-page limit. If a snapshot is unavailable, the session keeps the live memory and re-instantiates on restore. Memory growth re-instantiates instead of returning a crash-class error. Harness strings, including `module closed` and the session write failure, are harness traps. `EvalCheck` does not record a finding for those errors.

## Residual risk

- Integrator tokens no longer read manifests through GET `/api/tasks`. A tenant that needs its own manifest must use an admin path or a later per-tenant stamp. The create path is unchanged.
- Unsigned historical order bodies already committed with unknown fields stay as they were applied. Only new admissions strip padding.
- If the local reservation insert cannot attach to an intent row, the prepaid hold is missing. Reopen still refuses when the prepaid balance is below the re-lock, so custody is not debited twice. A miner can remain unpaid if the tenant already spent an unreserved refund; native-pending and settle drain are what keep that close from happening while a bounty is still open.
- Settle ACK now depends on the hub probe. A coordinator that cannot reach the hub will not clear the outbox. That is the fail-closed choice.
- Public global metrics redaction is in this tree and is not live until the hub node is deployed.
- No payout address was present in the 18 reports, so treasury payment and the hall entry stay blocked.

## Verification

Regression tests added in this pass cover short-budget churn at birth, queue-depth cap, verified owner overwrite, native-pending finalize refusal, public global-metrics redaction, source-root containment, manifest padding strip, settle retention behind padded creates, harness eval, and sync-peer demotion. The affected packages were re-run after those tests. The earlier claim round-robin test still requires both campaigns of one owner to receive claims.
