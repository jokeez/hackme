# Hunt differential (first slice)

Local/admin smoke: replay the **same frozen inputs** on two catalog builds or two pinned harnesses of one target family. The node rechecks every input.

This is **not** a proof that two versions or two implementations are equivalent. No divergence on those inputs means those inputs did not show a coordinator-observed difference.

## What shipped

- `POST /api/hunt/differential` (admin). Budget **0**. `pool_distributed` is rejected.
- Catalog pair: two distinct `target_id`s that share one stdin driver (`yajl` vs `yajl-210`).
- Local pair: two harness binaries under the repo or node data dir, plus a `family` label.
- Recorded differences, after coordinator/node replay only:
  - crash-class on one side, or a different crash-class bucket
  - sanitizer hit on one side
  - stable observable output mismatch when a harness actually prints output
- Timeouts and exec failures **fail closed**. They are not CLEAN and not a match.
- Worker `worker_report` is ignored. Payable or customer-facing divergence cannot come from a worker self-report.
- Caller-supplied `inputs_hex` / `corpus_dir` are capped at 32 unique inputs, 64 KiB each, 2 MiB total. Overflow, oversized files, and unreadable corpus entries are rejected; later inputs are not dropped and then sold as a complete smoke. Dotfiles and subdirectories are not inputs.
- Default catalog seeds (when neither `inputs_hex` nor `corpus_dir` is set) replay every unique non-empty product seed, up to the same 32-input / 64 KiB / 2 MiB fail-closed caps as caller-supplied corpora. Overflow is rejected; later seeds are not dropped and then sold as a complete smoke.

Default Hunt stays ASAN coverage-guided (`hunt_lite` / `hunt_standard` / `hunt_heavy`). Dig and hunt-regress are unchanged.

## What this is not

- Not OSS-Fuzz, not a CVE claim, not equivalence.
- Not a paid Hub Order. Do not list this on public Orders until a real buy path exists.
- Not a pool campaign. First slice is local/admin only.
- CLEAN / `no_divergence_on_inputs` is a smoke of those inputs.

## Example

```bash
# Admin token on the local node. Catalog versions of yajl.
curl -sS -X POST http://127.0.0.1:8080/api/hunt/differential \
  -H "X-Hackme-Admin-Token: $HACKME_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"family":"yajl_stdin","left_target_id":"yajl","right_target_id":"yajl-210"}'
```

Isolation stays on (`HACKME_HUNT_ISOLATE_STRICT` default). Differential catalog builds and replay ignore desk isolate/sandbox opt-out and use the same Hunt isolate runner as coordinator prove. A missing cage fail-closes; it is not a match.
