# Write hackme.env next to hackme.exe (ASCII, no BOM). Pool token from pool.miner.token is mandatory.
param(
    [Parameter(Mandatory = $true)][string]$InstallDir,
    [ValidateSet("auto", "cuda", "opencl", "cpu")][string]$GpuBackend = "auto",
    [string]$RigProfile = "",
    [switch]$NonInteractive,
    [switch]$RepairOnly
)

$ErrorActionPreference = "Stop"
# Batch "%~dp0" + closing quote turns trailing \ into an escaped quote - strip junk chars.
$dir = $InstallDir.Trim().Trim('"').TrimEnd([char]'\', '/')
if (-not $dir) { Write-Error "InstallDir is empty" }

$exePath = Join-Path -Path $dir -ChildPath "hackme.exe"
if (-not (Test-Path -LiteralPath $exePath)) {
    Write-Error "hackme.exe not found in $dir"
}

$poolFile = Join-Path -Path $dir -ChildPath "pool.miner.token"
if (-not (Test-Path -LiteralPath $poolFile)) {
    Write-Error "pool.miner.token missing in $dir - download a fresh installer from https://hackme.tech/downloads.html"
}
$poolToken = [System.IO.File]::ReadAllText($poolFile).Trim()
if (-not $poolToken -or $poolToken -eq "REPLACE_WITH_POOL_TOKEN" -or $poolToken -match 'REPLACE|YOUR_|TOKEN_HERE') {
    Write-Error "pool.miner.token is empty or placeholder - ask pool operator for a new release build."
}

$envPath = Join-Path $dir "hackme.env"
$admin = ""
$existingWid = ""
if (Test-Path $envPath) {
    foreach ($line in [System.IO.File]::ReadAllLines($envPath)) {
        if ($line -match '^\s*HACKME_ADMIN_TOKEN=(.*)$') {
            $admin = ($Matches[1] -replace '^["'']|["'']$', '').Trim()
        }
        if ($line -match '^\s*WORKER_ID=(.*)$') {
            $existingWid = ($Matches[1] -replace '^["'']|["'']$', '').Trim()
        }
    }
}
# Empty / placeholder admin must be regenerated - blank env var blocks Go dotenv load and breaks dashboard Mining API.
$freshIdentity = $false
if (-not $admin -or $admin -match '^(REPLACE|YOUR_|CHANGE_ME)') {
    $b = New-Object byte[] 24
    [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($b)
    $admin = ($b | ForEach-Object { $_.ToString("x2") }) -join ""
    $freshIdentity = $true
}
# New wallet/seed under a reused hostname WORKER_ID hits coordinator payout_address_locked (0 GH).
# Desktop payout identity is data\node_ed25519.seed. miner_submit_ed25519_seed.hex is only the
# fallback when that node seed is absent. An upgrade that already has either seed must keep WORKER_ID.
$nodeSeedPath = Join-Path -Path $dir -ChildPath "data\node_ed25519.seed"
$minerSeedPath = Join-Path -Path $dir -ChildPath "data\miner_submit_ed25519_seed.hex"
$hasSeed = (Test-Path -LiteralPath $nodeSeedPath) -or (Test-Path -LiteralPath $minerSeedPath)
if (-not $hasSeed) { $freshIdentity = $true }


# Rig profile / batch defaults
$batch = 16777216
$chunk = 4194304
$searchMs = 2500
$claimMs = 100
$tempPause = 83
$tempResume = 76
# Optional floor only when kernel timing fails - never pin pool GH/s (see HACKME_GPU_HASHRATE_FLOOR_GHS).
$floorGhs = ""

$gpuVendor = ""
$gpuJson = Join-Path $dir "gpu_detect.json"
if (-not $RigProfile -and (Test-Path $gpuJson)) {
    try {
        $g = Get-Content $gpuJson -Raw | ConvertFrom-Json
        if ($g.rig_profile) { $RigProfile = $g.rig_profile }
        if ($GpuBackend -eq "auto" -and $g.suggest_backend) { $GpuBackend = $g.suggest_backend }
        if ($g.vendor) { $gpuVendor = [string]$g.vendor }
    } catch { }
}

$hasOpenCLBin = Test-Path -LiteralPath (Join-Path -Path $dir -ChildPath "workerpoh-opencl.exe")
$hasCudaBin = Test-Path -LiteralPath (Join-Path -Path $dir -ChildPath "workerpoh-cuda.exe")

# NVIDIA desktop: align with Linux fair pool (100ms claim cooldown; longer GPU search window).
if (-not ($RigProfile -match '^amd_rx580') -and ($gpuVendor -match 'NVIDIA' -or $GpuBackend -eq 'cuda')) {
    $searchMs = 12000
    $claimMs = 100
    $batch = 16777216
    $chunk = 4194304
    if ($hasCudaBin) {
        $GpuBackend = 'cuda'
        Write-Host 'NVIDIA: workerpoh-cuda.exe (CUDA with automatic OpenCL fallback if NVRTC/driver mismatch).'
    } elseif ($hasOpenCLBin) {
        $GpuBackend = 'opencl'
        Write-Host 'NVIDIA on Windows: OpenCL worker (workerpoh-opencl.exe). For native CUDA use HackMe OS ISO or Linux bundle (rc11j).'
    }
}

switch ($RigProfile) {
    "amd_rx580_2048sp" {
        if ($GpuBackend -eq "cuda") { $GpuBackend = "auto" }
        if ($hasOpenCLBin -and ($GpuBackend -eq "auto" -or $GpuBackend -eq "opencl")) { $GpuBackend = "opencl" }
        $batch = 1048576; $chunk = 524288; $searchMs = 4500; $claimMs = 28000
        $tempPause = 78; $tempResume = 72
        # No fixed CALIBRATE_GHS - worker measures OpenCL kernel time.
    }
    "amd_rx580_generic" {
        if ($hasOpenCLBin -and ($GpuBackend -eq "auto" -or $GpuBackend -eq "opencl")) { $GpuBackend = "opencl" }
        $batch = 2097152; $chunk = 1048576; $searchMs = 4000; $claimMs = 28000
        $tempPause = 80; $tempResume = 74
    }
}

$gpuDisable = ""
if ($GpuBackend -eq "cpu") {
    $GpuBackend = "auto"
    $gpuDisable = "1"
    $batch = 1048576
}

if (-not (Test-Path -LiteralPath (Join-Path -Path $dir -ChildPath "logs"))) {
    New-Item -ItemType Directory -Path (Join-Path -Path $dir -ChildPath "logs") -Force | Out-Null
}
if (-not (Test-Path -LiteralPath (Join-Path -Path $dir -ChildPath "data"))) {
    New-Item -ItemType Directory -Path (Join-Path -Path $dir -ChildPath "data") -Force | Out-Null
}

$hostBase = 'worker-' + (($env:COMPUTERNAME).ToLower() -replace '[^a-z0-9-]', '-')
$hostBase = $hostBase.Trim('-')
if (-not $hostBase -or $hostBase -eq 'worker-') { $hostBase = 'worker-desktop' }
$hostWid = $hostBase
if ($existingWid -and $hasSeed) {
    $hostWid = $existingWid
} elseif ($freshIdentity -or -not $existingWid) {
    $sb = New-Object byte[] 3
    [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($sb)
    $suf = ($sb | ForEach-Object { $_.ToString("x2") }) -join ""
    $hostWid = "$hostBase-$suf"
}

function Test-HackmeUrlDone([string]$Uri) {
    $curl = Get-Command curl.exe -ErrorAction SilentlyContinue
    if ($curl) {
        & $curl.Source @("-fsS", "--http1.1", "--connect-timeout", "5", "--max-time", "8", "-o", "NUL", $Uri) | Out-Null
        return ($LASTEXITCODE -eq 0)
    }
    try {
        $resp = Invoke-WebRequest -Uri $Uri -UseBasicParsing -TimeoutSec 8
        return ($resp.StatusCode -ge 200 -and $resp.StatusCode -lt 300)
    } catch {
        return $false
    }
}

function Test-HackmeClaimDone([string]$Base) {
    $uri = ($Base.TrimEnd('/') + "/api/fuzz/work/claim_batch")
    $curl = Get-Command curl.exe -ErrorAction SilentlyContinue
    if ($curl) {
        $bodyFile = Join-Path $env:TEMP "hackme-claim-probe.txt"
        $code = & $curl.Source @("-sS", "--http1.1", "--connect-timeout", "5", "--max-time", "8", "-o", $bodyFile, "-w", "%{http_code}", "-X", "POST", "-H", "Content-Type: application/json", "-d", "{\"worker_id\":\"path-probe\"}", $uri)
        $body = ""
        if (Test-Path $bodyFile) { $body = Get-Content -Raw -ErrorAction SilentlyContinue $bodyFile }
        Remove-Item -Force -ErrorAction SilentlyContinue $bodyFile
        if ($code -eq "403" -and $body -match "error code: 10|cloudflare") { return $false }
        return ($LASTEXITCODE -eq 0 -and $code -match '^[0-9]{3}$' -and $code -ne '000')
    }
    try {
        $resp = Invoke-WebRequest -Uri $uri -Method POST -Body '{"worker_id":"path-probe"}' -ContentType "application/json" -UseBasicParsing -TimeoutSec 8
        return ($resp.StatusCode -gt 0)
    } catch {
        if ($_.Exception.Response -and [int]$_.Exception.Response.StatusCode -gt 0) { return $true }
        return $false
    }
}

$publicBase = "https://hackme.tech"
$coordUrl = "https://hackme.tech/pool/coordinator"
if (-not (Test-HackmeUrlDone "$publicBase/api/status?lite=1")) {
    if (Test-HackmeUrlDone "https://dl.hackme.tech/api/status?lite=1") {
        $publicBase = "https://dl.hackme.tech"
        Write-Host "using $publicBase (hackme.tech status did not finish)"
    }
}
if (-not (Test-HackmeUrlDone "$coordUrl/health") -or -not (Test-HackmeClaimDone $coordUrl)) {
    if ((Test-HackmeUrlDone "https://pool-direct.hackme.tech:18443/health") -and (Test-HackmeClaimDone "https://pool-direct.hackme.tech:18443")) {
        $coordUrl = "https://pool-direct.hackme.tech:18443"
        Write-Host "using $coordUrl (public coordinator claim path did not finish)"
    }
}

$lines = @(
    "HACKME_PUBLIC_AUTHORITY_BASE=$publicBase",
    "HACKME_CANONICAL_CHAIN_URL=$publicBase",
    "HACKME_ADMIN_TOKEN=$admin",
    "HACKME_POOL_COORDINATOR_TOKEN=$poolToken",
    "HACKME_REQUIRE_ADMIN_TOKEN=1",
    "HACKME_DESKTOP_MODE=1",
    # EXPOSE embeds admin_token in HTML; local-auth JSON already re-syncs the UI.
    "HACKME_DESKTOP_EXPOSE_ADMIN_TOKEN=0",
    "HACKME_RIG_PROFILE_AUTO=0",
    "HACKME_GPU_BACKEND=$GpuBackend",
    "HACKME_WORKER_BATCH_SIZE=$batch",
    "GPU_CHUNK=$chunk",
    "SEARCH_TIMEOUT_MS=$searchMs",
    "HACKME_WORKER_CLAIM_COOLDOWN_MS=$claimMs",
    "HACKME_GPU_TEMP_PAUSE_C=$tempPause",
    "HACKME_GPU_TEMP_RESUME_C=$tempResume",
    "HACKME_DESKTOP_GPU_POOL=1",
    "HACKME_BIND_ADDR=127.0.0.1:8080",
    "HACKME_INTEGRATOR_SELF_REGISTER=1",
    "HACKME_WORKER_SIGN_SUBMITS=1",
    "WORKER_ID=$hostWid",
    "HACKME_WORKER_WATCHDOG=1",
    "HACKME_WORKER_WATCHDOG_SEC=45",
    "HACKME_WORKER_HEARTBEAT_STALE_SEC=180",
    "HACKME_WORKER_HEARTBEAT_GRACE_SEC=120",
    "HACKME_WORKER_LOCK_DIR=$($dir.TrimEnd('\'))\logs",
    "HACKME_FUZZ_SETTLE_PULL=0",
    "HACKME_POOL_COORDINATOR_URL=$coordUrl",
    "HACKME_WORKER_HYBRID_FUZZ=1",
    "HACKME_WORKER_HYBRID_FUZZ_MODE=inline"
)
if ($RigProfile) { $lines += "HACKME_RIG_PROFILE=$RigProfile" }
if ($floorGhs) { $lines += "HACKME_GPU_HASHRATE_FLOOR_GHS=$floorGhs" }
if ($gpuDisable) { $lines += "HACKME_GPU_DISABLE=$gpuDisable" }
# Hard-lock AMD RX profiles: never leave auto/150ms cooldown from stale merges.
if ($RigProfile -match '^amd_rx580') {
    $lines = @($lines | Where-Object { $_ -notmatch '^(HACKME_GPU_BACKEND|HACKME_WORKER_CLAIM_COOLDOWN_MS|HACKME_CUDA_CALIBRATE_GHS)=' })
    $lines += 'HACKME_GPU_BACKEND=opencl'
    $lines += 'HACKME_WORKER_CLAIM_COOLDOWN_MS=28000'
}

$utf8NoBom = New-Object System.Text.UTF8Encoding $false
[System.IO.File]::WriteAllLines($envPath, $lines, $utf8NoBom)

# Lock down wallet/miner seeds (NTFS ACL). Open ACLs + Go Mode.Perm 0666 used to brick Start Worker.
$dataDir = Join-Path -Path $dir -ChildPath "data"
if (-not (Test-Path -LiteralPath $dataDir)) {
    New-Item -ItemType Directory -Path $dataDir -Force | Out-Null
}
foreach ($seedName in @("node_ed25519.seed", "miner_submit_ed25519_seed.hex")) {
    $seedPath = Join-Path -Path $dataDir -ChildPath $seedName
    if (-not (Test-Path -LiteralPath $seedPath)) { continue }
    try {
        icacls $seedPath /inheritance:r | Out-Null
        icacls $seedPath /grant:r "${env:USERNAME}:(R,W)" | Out-Null
        icacls $seedPath /grant:r "SYSTEM:(F)" | Out-Null
    } catch {
        Write-Host "WARN: could not tighten ACL on $seedPath"
    }
}

Write-Host "OK: $envPath"
Write-Host "Admin token: stored in hackme.env"
Write-Host "Pool token: configured ($($poolToken.Length) chars)"
Write-Host "GPU backend: $GpuBackend$(if ($RigProfile) { " rig $RigProfile" })"

if (-not $RepairOnly) {
    $desktopBat = Join-Path $env:USERPROFILE "Desktop\Start HackMe Miner.bat"
    $shortcut = @(
        "@echo off",
        "cd /d `"$dir`"",
        "call start_hackme_miner.bat"
    )
    [System.IO.File]::WriteAllLines($desktopBat, $shortcut, $utf8NoBom)
    Write-Host "Desktop shortcut: $desktopBat"
}
