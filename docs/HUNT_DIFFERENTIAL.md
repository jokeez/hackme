# Hunt differential (was / became)

Two products share this replay:

1. **Local/admin smoke** — `POST /api/hunt/differential`. Admin token. Budget **0**. `pool_distributed` is rejected.
2. **Paid Hub Order** — package **`hunt_diff`**, list price **20 HMC** (floor **15**). Same 50/50 Hunt escrow as Lite. Buy through Orders (`POST /api/orders/pool/hunt` or paid `POST /api/hunt/campaigns`). There is no free public differential path.

The node/coordinator rechecks every frozen input on both sides. A worker self-report is ignored. Worker `edges_touched` is untrusted here as everywhere else in Hunt.

This is **not** a proof that two versions or two implementations are equivalent. No divergence on those inputs means those inputs did not show a coordinator-observed difference. CLEAN / `no_divergence_on_inputs` is not a CVE proof, not OSS-Fuzz, and not faster-than-libFuzzer marketing. Pool workers do not run `hunt_diff`. A two-commit order requires `inputs_hex`.

## Paid Hub Order

A customer names two sides of the **same target family**:

- two catalog target ids that share one stdin driver (`yajl` vs `yajl-210`), or
- two published harness hashes plus a `family` label (binaries the customer already built), or
- two full 40-hex commits, a `family` label, a harness `source_rel` or synth spec, and `repo.git_url` (public `https` on the hub) or a customer-node `repo.path`.

When both commits are full SHAs and a harness source or synth spec is named, Hunt pins both commits, builds both harnesses, and then runs the same coordinator recheck. That order must also send the frozen `inputs_hex` (or, on a customer node, `corpus_dir`). Catalog seeds are the default only for catalog-id and published-hash orders. Abbreviated commit strings on a catalog or hash order stay labels only. Two hashes produced by [harness-for-hire](HUNT_HARNESS_FOR_HIRE.md) (`hunt_harness`) may still be named here.

On a funded node:

```bash
hackme-fuzzing hunt create --package hunt_diff --family packet \
  --left-commit <40-hex> --right-commit <40-hex> \
  --git-url https://github.com/example/repo.git --source fuzz/target.c \
  --input-hex 7b7d
```

Hub create still rejects customer `inventory.path`, local `left_harness` / `right_harness`, and `corpus_dir`. Catalog and hash orders replay catalog seeds unless the caller sends `inputs_hex`. Two-commit orders must send `inputs_hex`.

Execution stays on the **hub/coordinator recheck path**. Pool workers do not run differential shards. A two-commit build stays in the local harness store of the node that compiled it and is not uploaded for pool workers. `pool_distributed` worker execution is off for this SKU because a fail-closed pool replay of both sides is not in this stage. The Hub order still charges prepaid escrow.

Customer-facing results are only coordinator-rechecked differences:

- crash-class on one side, or a different crash-class bucket
- sanitizer hit on one side
- stable observable output mismatch when a harness actually prints output

Timeouts, exec failures, cap overflow, missing harness, and family mismatch **fail closed**. They are not CLEAN and not a match.

Private-repo rules apply. The report opens with `X-Hackme-Report-Token` for the payer. Harness bytes and corpus are not a public download. Claims and coordinator rows do not carry payer pin path, git URL, inventory root, or source-relative path. `public_proof` stays off.

Input caps: **32** unique inputs, **64 KiB** each, **2 MiB** total. Overflow is rejected; later inputs are not dropped and then sold as a complete run.

Default Hunt stays ASAN coverage-guided (`hunt_lite` / `hunt_standard` / `hunt_heavy`). Dig and hunt-regress are unchanged. Do not advertise MSAN as this SKU.

## Local/admin smoke

- Catalog pair: two distinct `target_id`s that share one stdin driver.
- Local pair: two harness binaries under the repo or node data dir, plus a `family` label.
- Recorded differences after coordinator/node replay only, same kinds as the paid order.
- Caller-supplied `inputs_hex` / `corpus_dir` use the same 32 / 64 KiB / 2 MiB fail-closed caps.
- Default catalog seeds replay every unique non-empty product seed, up to those caps.

CLEAN / `no_divergence_on_inputs` is a smoke of those inputs.

## Example (admin smoke)

```bash
# Admin token on the local node. Catalog versions of yajl.
curl -sS -X POST http://127.0.0.1:8080/api/hunt/differential \
  -H "X-Hackme-Admin-Token: $HACKME_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"family":"yajl_stdin","left_target_id":"yajl","right_target_id":"yajl-210"}'
```

## Example (paid Hub order)

```bash
curl -sS -X POST "$HUB/api/orders/pool/hunt" \
  -H "X-Hackme-Admin-Token: $ORDERS_PUBLISH_TOKEN" \
  -H "X-Hackme-Orders-Owner-Ref: $OWNER" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: diff-yajl-once" \
  -d '{"package":"hunt_diff","family":"yajl_stdin","left_target_id":"yajl","right_target_id":"yajl-210","budget_hmc":20}'
```

Read the report with `X-Hackme-Report-Token`. Isolation stays on (`HACKME_HUNT_ISOLATE_STRICT` default). Differential catalog builds and replay ignore desk isolate/sandbox opt-out and use the same Hunt isolate runner as coordinator prove. A missing cage fail-closes; it is not a match.
