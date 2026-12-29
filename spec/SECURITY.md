# Security and Boundaries HackMe

## Threat model

- A **local developer node** still listens to **127.0.0.1** by default. That default is not the live hub.
- The live hub **https://hackme.tech** publishes selected `/api/...` and `/pool/coordinator/...` routes through nginx. The hub API is public, not localhost-only.
- **Fail-closed production defaults:** coordinator admin token is required (`HACKME_COORDINATOR_REQUIRE_ADMIN_TOKEN` defaults on). **`POST /api/tasks` requires developer authentication**. Node mutating routes require `HACKME_ADMIN_TOKEN`.
- Base **`data/hackme.db`** contains copies of blocks; file access = full control over the "balance" on this machine (no cryptographic file protection against the same OS user).

## WASM sandbox

- Optional **CUDA** (`-tags cuda`) and **OpenCL** (`-tags opencl`) paths compile and execute **trusted** kernels from the repository (NVRTC / OpenCL C); trust only your assembly. Multiple GPUs - separate contexts, common atomic search `nonce`. The GPU candidate still passes **WASM `eval`** on the CPU before writing the block.
- Performed in **wazero** with a separate runtime; calls are serialized **mutex** (no parallel `eval` from different goroutines on the same instance).
- For each call `eval` a **timeout** is set (`internal/sandbox`, `WasmEvalTimeout`). Further optional: memory/instruction limit (wazero API), policy for third-party modules.
- Any future tasks from “customers” should only come as **agreed** code/bytecode (NDA, testing permission).

## Legal (reminder)

- Do not use the network for unauthorized access to third party systems.
- Token/"coin" on the live network is HMC with a published genesis treasury; this file is not a listing or investment claim.

## Recommended production node settings

- TLS on the reverse proxy, admin authentication, secrets outside the repository.
- Backup `data/hackme.db`.
- Dependency audit (`govulncheck`).
- Coordinator bind remains loopback; public clients use the nginx prefixes.
