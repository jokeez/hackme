# HMS backend (committed)

> **Prelaunch, but not absent from the hub.** The lane is **not enabled**: `HACKME_HMS_LANE_ENABLED` is unset on `hackme.tech` and nothing circulates — one holder (the treasury), one transaction ever, and that is the genesis mint itself with a zero fee. What *is* on the hub, checked 2026-12-25: `hackme-hms-coordinator` is running, public `/api/hms/pool/stats` answers, and after the epoch-rollover deploy the live epoch is no longer stuck at 1 (epoch 3, unsealed, 0 storage workers, payouts off). The chain still carries the 105,000 HMS genesis float. Use this page for local dev; the lane itself opens on a dedicated host.

Production HMS lane code lives in the **main repo** (not only `adapters/hms/`).

## Binaries

| Binary | Role |
|--------|------|
| `cmd/hmscoordinator` | Epochs, manifest Merkle, PoSt challenges, seal work, pool stats |
| `cmd/workerstorage` | Disk worker — register, answer challenges |
| `cmd/workerseal` | CPU seal grinder (dev); ASIC via Stratum on coordinator |

## Local dev

```bash
# Terminal 1 — coordinator only
bash scripts/ops/hms_coordinator_up.sh

# Or full local pilot (disk + seal + stratum smoke)
bash scripts/ops/hms_local_pilot.sh          # or scripts/local/ops/hms_local_pilot.sh
bash scripts/ops/hms_local_pilot.sh stop

# Readiness gate (CI / desk, no multi-GB disk)
bash scripts/tests/hms_readiness_gate.sh

# Terminal 2 (optional storage worker)
go build -o bin/workerstorage ./cmd/workerstorage
HACKME_HMS_COORDINATOR_URL=http://127.0.0.1:18082 bin/workerstorage

# Terminal 3 (after epoch freeze — shorten epoch for test)
HMS_EPOCH_SECONDS=120 HMS_FREEZE_AFTER_SEC=60 HMS_SEAL_WINDOW_SEC=50 \
  go run ./cmd/workerseal
```

Stats: `curl -s http://127.0.0.1:18082/api/pool/stats | jq`

Lane stays **prelaunch** until `HACKME_HMS_LANE_ENABLED=1` on the dedicated host. Hub must not set that flag.

## Anti-abuse (MVP)

- Per-IP + per-worker rate limits (`AbuseGuard`)
- Quota min/max per storage worker
- Ed25519 on storage/seal submits (HTTP)
- Challenge expiry + strikes → epoch ban
- Duplicate seal nonce rejected
- **No seal ⇒ no payout** (`payouts_enabled` on epoch row)
- Chunk assign only before freeze

## ASIC (pilot)

Set on coordinator:

```bash
HMS_STRATUM_ENABLE=1
HMS_STRATUM_ADDR=:3334
HMS_STRATUM_INSECURE=1   # pilot Stratum only — HTTP /api/seal/submit always requires registered pubkey sig
```

Point Antminer/stratum client at heavy VPS port 3334 when nginx exposes it.

## Deploy

Heavy VPS #2 only — see [HMS_PUBLIC_ROADMAP.md](HMS_PUBLIC_ROADMAP.md). Hub nginx later: `/pool/hms/` → `:18082`.
