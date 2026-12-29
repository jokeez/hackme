# Harness for hire

Most repositories do not ship `LLVMFuzzerTestOneInput`. This paid SKU is the entry for that case.

Package **`hunt_harness`**, list price **20 HMC** (floor **15**). Same 50/50 Hunt escrow as Lite. Buy through Orders (`POST /api/orders/pool/hunt` or paid `POST /api/hunt/campaigns`).

The customer pins **one commit**, names a target description, and either:

1. asks the **hub** to clone a **public** `https` git URL at that commit and build **one** C/C++ harness from `source_rel`, or
2. builds on the **customer's own node** and uploads / attaches the published harness hash, or
3. uploads one compiled C/C++ harness with `POST /api/orders/pool/hunt/harness` (36 MiB max) and attaches the returned hash.

The hub then publishes the harness hash and starts **Hunt Lite**. The payer report stays on `X-Hackme-Report-Token`. `public_proof` stays off.

Pool workers receive **only** the published harness under an **active lease**. They do not receive the tree, pin path, git URL, inventory root, or source-relative path.

## What is automatic

- Pin a commit SHA (7–40 hex). A branch name is not a pin.
- Compile one C/C++ file that already exports `LLVMFuzzerTestOneInput`, plus the existing sibling-helper rules used by inventory Hunt.
- With `template_accept=true`, wrap that file in the Hunt stdin driver. Link still fails closed if the file does not actually export `LLVMFuzzerTestOneInput`.
- Publish the harness (36 MiB max), start Hunt Lite, keep the report payer-only.

## What is not automatic

- Writing `LLVMFuzzerTestOneInput` from a function name or prose `target_desc`. That field is a label for the job, not a synthesizer.
- Arbitrary CMake / Meson / Make / Bazel project builds.
- Arbitrary Rust crates. Customer Rust inventory auto-build stays fail-closed. Catalog Rust targets are separate.
- Cloning a private git URL on the hub (credentials in the URL are rejected). Private trees stay on the customer node; upload or attach the compiled harness.
- Handing source to pool workers.
- Claiming CLEAN is a CVE result, or that Hunt is better than OSS-Fuzz.

Default Hunt stays ASAN. Do not advertise MSAN as this SKU.

## Hub rules

Hub create still rejects customer `inventory.path` and customer filesystem `repo.path`. `hunt_lite` / Standard / Heavy still reject `git_url`. Only `hunt_harness` may clone a public git URL on the hub, and only at a commit pin.

Fail closed on missing pin, path traversal, SSRF / private git hosts, build failure, oversized harness, and hash / content mismatch. Build happens **before** escrow.

`hunt_diff` can compare two harness hashes produced by this path. The differential order itself still does not clone git or build from source. `no_divergence_on_inputs` is not equivalence.

## Example (hub build, public repo)

```bash
curl -sS -X POST "$HUB/api/orders/pool/hunt" \
  -H "X-Hackme-Admin-Token: $ORDERS_PUBLISH_TOKEN" \
  -H "X-Hackme-Orders-Owner-Ref: $OWNER" \
  -H "Content-Type: application/json" \
  -H "Idempotency-Key: hire-once" \
  -d '{"package":"hunt_harness","commit":"0123456789abcdef0123456789abcdef01234567","target_desc":"packet parser","source_rel":"fuzz/target.c","template_accept":true,"budget_hmc":20,"repo":{"git_url":"https://github.com/example/repo.git"}}'
```

Read the report with `X-Hackme-Report-Token`.
