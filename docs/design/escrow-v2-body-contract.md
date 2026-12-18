# Escrow v2 body contract — stage 1

Status: **serialization contract used by the gated v2 path**. Production activation is an operator env value on hub and witness, not a body-contract field.

Implementation: `api/escrowv2`. The chain kernel uses this exact body and canonical encoder. Local reservation validates the same public terms, with an additional custody check. No legacy timestamp/wallet fields enter the public body or receipt fingerprint. The gated producer registers this kind only at or above the operator activation height; HTTP stays default-off until an operator env flag enables it. Live hub and witness set that height to `645000`, the live tip is already past it, and the live hub has the HTTP flag enabled. Admit is active for the next block.

## Wire identity

- Kind/version: `fuzz_escrow_open_v2`; no separate `version` field.
- Body is a UTF-8 JSON object with `operation_id`, then `open`.
- Every member is present, including empty payer and zero fee legs.
- `open` member order: `campaign_id`, `payer_address`, `debit_address`, `debit_units`, `budget_units`, `runs_pool_units`, `bounty_pool_units`, `budget_runs`, `per_run_units`, `escrow_split`, `fee_asset`, `fee_burn_units`, `fee_platform_units`, `fee_sup_units`.
- All numeric fields are unsigned decimal JSON integers. No float conversion, exponent notation, strings, signs, nulls, or fractional values. Wire uint64 round-trips losslessly; valid economic terms additionally fit signed SQLite integers.
- Canonical encoding is the output of `Body.CanonicalJSON`: no whitespace, declaration-order members, JSON string escaping as Go `encoding/json.Marshal` (including HTML escaping), no optional/omitted members.
- `DecodeCanonical` compares input bytes with the re-encoded typed object. Unknown, duplicate, missing, case-variant or reordered members, alternate escapes, trailing bytes and invalid UTF-8 are rejected rather than normalized.
- Maximum body size: 4096 bytes.
- Fingerprint: lowercase hex SHA-256 of UTF-8 kind + byte `0x1f` + canonical body. Chain tests cross-check it against `BlockTx.HashHex`.

Canonical fixture:

```json
{"operation_id":"op-1","open":{"campaign_id":"campaign-1","payer_address":"","debit_address":"HMC-1111111111111111","debit_units":102,"budget_units":100,"runs_pool_units":20,"bounty_pool_units":80,"budget_runs":2,"per_run_units":10,"escrow_split":"20_80","fee_asset":"HMC","fee_burn_units":1,"fee_platform_units":1,"fee_sup_units":0}}
```

Fingerprint: `fa2ede554f10c21256b1e3c5c4579aad6fb8a410ed54a2c253ae64478492598e`.

## State-independent terms

`ValidateTerms` is separate from serialization and identity. A parseable operation with invalid business terms still needs a fingerprint for a future deterministic rejection receipt.

- Operation ID: 1–128 ASCII lowercase letters, digits, `_` or `-`. Clients must persist one unique ID for each logical operation; an identical retry reuses it. IDs have no automatic normalization or entropy generation. Future authorization must bind the complete body; an operation ID alone grants nothing.
- Campaign ID: same alphabet, 1–256 bytes.
- Debit address: `HMC-` followed by 16 or 64 lowercase hexadecimal digits.
- Optional payer: normalized prepaid key, `HMC-` plus 16 lowercase hexadecimal digits. It is a committed eventual owner/refund identity, not prepaid authorization. Pairing a payer with the chain's designated custody address is a later chain validation responsibility, not a caller-selected parameter of this package.
- Splits: `20_80`, `40_60`, `50_50`. This package checks the tag and pool sums, not fee pricing or allocation policy.
- Fee asset is explicit `HMC` or `SUP`, including zero-fee operations; empty/lowercase asset is invalid.
- All numeric terms are at most `2^63-1`. Budget, number of runs, runs pool and per-run units are positive.
- Runs pool + bounty pool = budget; per-run units × number of runs = runs pool. Overflow is rejected.
- HMC fee: debit = budget + burn fee + platform fee; SUP fee units = 0.
- SUP fee: debit = budget; SUP fee units = burn fee + platform fee (fixed proposed conversion 1:1).

Neither `ValidateTerms` nor `Fingerprint` checks canonical funding, signatures, tenant ownership, current fee policy, chain address activation, uniqueness, reservation availability, or inclusion. Those checks must be implemented at their explicit future boundaries.

## Compatibility and activation

Existing v1 clients and endpoints do not change while the next block is below `HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT`. After that height, Dig/Hunt creates emit a pending reservation and never treat a successful local serialization as a spendable escrow response. Supporting this package is not capability negotiation and does not enable any enforcement toggle.

While the next block is below `HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT`, the block dispatcher must still return `unknown_kind` for this kind and commit no effects. A regression test locks the unset default. The gated producer/import path may apply the kind only at/above the configured height. Live hub and witness set that operator env to `645000`, and the live tip is already past it. HMS rules, historical correction and header hash stay unchanged. The height is an operator env value, not a body-contract field.

## Binding increment

The private canonical kernel now aliases the public body and uses its canonical
encoder. Local reservation shares public term validation and adds the designated
custody pairing check. Public structural/terms failures receive `invalid_terms`;
invalid custody receives `invalid_custody`. No historical v1 rejection code changes.
The earlier private prototype's fine-grained rejection labels are not a published
or activated consensus contract. No old canonical receipt is rewritten.

Legacy empty-asset/zero-fee pending intents are grandfathered locally only after
validating every other public term and matching a persisted pending identity.
A verified old full-body hash may be rewritten to the same terms-only local hash;
resource rows remain unchanged. New empty-asset requests are rejected. These rows
are not silently relabelled `HMC` or submitted as public v2 bodies: explicit
reconciliation before queueing is required. Invalid old terms fail closed and
retain their reservation for operator reconciliation/cancellation.

Binding tests assert public canonical bytes produce the public fingerprint in
HMC and SUP accepted receipts, and reject private-only identifiers/fee spellings.
Below the operator activation height the live dispatcher still returns
`unknown_kind`. HTTP admission, ownership persistence, selection/cancel,
projection and dispatch are gated by later increments and the same height.
