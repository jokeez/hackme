# Harness for hire

Most repositories do not ship `LLVMFuzzerTestOneInput`. This paid SKU builds and publishes a harness the customer already has, or writes one C harness that calls a function the customer named. It does not discover that function from prose.

Package **`hunt_harness`**, list price **20 HMC** (floor **15**). Same 50/50 Hunt escrow as Lite. Buy through Orders (`POST /api/orders/pool/hunt` or paid `POST /api/hunt/campaigns`).

The customer pins **one commit**, names a target description, and either:

1. asks the **hub** to clone a **public** `https` git URL at that commit and build **one** C/C++ harness from `source_rel`, or from `synth_include` + `synth_symbol` + `synth_shape`. That public pin is the product Orders Start path.
2. On a local lab node, builds on the customer's own tree. Closed-source compiled-binary attach is not an Orders Start path: the Orders UI cannot attach a published harness hash, and hub pool create still rejects a customer `inventory.path` and `repo.path`.
3. `POST /api/orders/pool/hunt/harness` can upload one compiled harness (36 MiB max) for an operator/API attach. That is not a customer Start button.

The hub then publishes the harness hash and starts **Hunt Lite**. The payer report stays on `X-Hackme-Report-Token`. `public_proof` stays off.

Pool workers receive **only** the published harness under an **active lease**. They do not receive the tree, pin path, git URL, inventory root, or source-relative path.

## What is automatic

- Pin a full 40-hex commit SHA. A branch name or abbreviated SHA is not a pin.
- Compile one C/C++ file that already exports `LLVMFuzzerTestOneInput`, plus the existing sibling-helper rules used by inventory Hunt.
- With `template_accept=true`, wrap that file in the Hunt stdin driver. Link still fails closed if the file does not actually export `LLVMFuzzerTestOneInput`.
- Publish the harness (36 MiB max), start Hunt Lite, keep the report payer-only.

## What is not automatic

- Discovering a function from prose `target_desc`. That field is a label for the job.
- A synth call whose header, symbol, or shape does not compile and link. Supported shapes are `bytes_size` (`symbol(data, size)`) and `bytes_size_cstr` (NUL-terminated copy, then `symbol(text, size)`). The symbol must have C linkage.
- Arbitrary CMake / Meson / Make / Bazel project builds.
- Arbitrary Rust crates. Customer Rust inventory auto-build stays fail-closed. Catalog Rust targets are separate.
- Cloning a private git URL on the hub. Hub clone is public `https` only: no SSH, no redirects, and private / link-local / metadata hosts are rejected. Private trees stay on the customer node. Uploading or attaching a compiled harness is not an Orders Start path.
- Handing source to pool workers.
- Claiming CLEAN is a CVE result, or that Hunt is better than OSS-Fuzz.

Default Hunt stays ASAN. Do not advertise MSAN as this SKU.

## Hub rules

Hub create still rejects customer `inventory.path` and customer filesystem `repo.path`. `hunt_lite` / Standard / Heavy still reject `git_url`. `hunt_harness`, and `hunt_diff` with two full commit pins, may clone a public git URL on the hub at those pins.

Fail closed on missing pin, path traversal, SSRF / private git hosts, build failure, oversized harness, and hash / content mismatch. Build happens **before** escrow.

`hunt_diff` can compare two harness hashes produced by this path, or pin two commits and build both harnesses itself. A two-commit order must name the frozen `inputs_hex`. `no_divergence_on_inputs` is not equivalence.

## Example (hub build, public repo)

Hub create also requires owner-proof v2 headers (`X-Hackme-Orders-Owner-PubKey`, `X-Hackme-Orders-Owner-Sig`, `X-Hackme-Orders-Owner-Ts`, `X-Hackme-Orders-Owner-Nonce`). Sign them as described in [ORDERS_PUBLISH.md](ORDERS_PUBLISH.md).

```bash
curl -sS -X POST "$HUB/api/orders/pool/hunt" \
  -H "X-Hackme-Admin-Token: $ORDERS_PUBLISH_TOKEN" \
  -H "X-Hackme-Orders-Owner-Ref: $OWNER" \
  -H "X-Hackme-Orders-Owner-PubKey: $OWNER_PUBKEY" \
  -H "X-Hackme-Orders-Owner-Sig: $OWNER_SIG" \
  -H "X-Hackme-Orders-Owner-Ts: $OWNER_TS" \
  -H "X-Hackme-Orders-Owner-Nonce: $OWNER_NONCE" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: hire-once" \
  -d '{"package":"hunt_harness","commit":"0123456789abcdef0123456789abcdef01234567","target_desc":"packet parser","source_rel":"fuzz/target.c","template_accept":true,"budget_hmc":20,"repo":{"git_url":"https://github.com/example/repo.git"}}'
```

On a funded node, `hackme-fuzzing hunt create --package hunt_harness --commit <40-hex> --target-desc "packet parser" --source fuzz/target.c --git-url https://github.com/example/repo.git` sends those fields. A synth order uses `--synth-include`, `--synth-symbol`, and `--synth-shape` instead of `--source`. Hub buyers can also `POST /api/orders/pool/hunt` with the signed Orders headers.

Read the report with `X-Hackme-Report-Token`.
