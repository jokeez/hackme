# HackMe miner self-update (W1) - Windows
# Reads latest.json, downloads zip or prefers installer note, verifies SHA256,
# replaces binaries, never overwrites hackme.env / data / logs.
#
# Usage (from install dir or repo):
#   powershell -ExecutionPolicy Bypass -File scripts\ops\update_hackme_miner.ps1
#   powershell -File update_hackme_miner.ps1 -InstallDir "$env:LOCALAPPDATA\HackMe" -DryRun
#
# Env: HACKME_LATEST_URL
#      HACKME_UPDATE_SIG_MODE = require (default) | warn | off - ed25519 latest.json.sig
#      HACKME_UPDATE_PUBKEY    = path to hackme_update_ed25519.pub.pem

param(
  [string]$InstallDir = "",
  [string]$LatestUrl = $env:HACKME_LATEST_URL,
  [switch]$DryRun,
  [switch]$Force,
  [switch]$PreferZip
)

$ErrorActionPreference = "Stop"
function Log([string]$m) { Write-Host "[hackme-update] $m" }

$SigMode = if ($env:HACKME_UPDATE_SIG_MODE) { $env:HACKME_UPDATE_SIG_MODE.ToLowerInvariant() } else { "require" }
if (@("warn", "require", "off") -notcontains $SigMode) {
  throw "HACKME_UPDATE_SIG_MODE must be warn|require|off"
}

# Prefer curl.exe (Win10+) over Invoke-WebRequest: fewer TLS/proxy locale surprises on PS 5.1.
function Download-Url([string]$Uri, [string]$OutFile, [int]$TimeoutSec = 60) {
  if ($Uri -like "file://*") {
    Copy-Item ($Uri -replace "^file:///", "" -replace "^file://", "") $OutFile -Force
    return
  }
  if ($Uri -notlike "https://*") { throw "non-https download URL refused: $Uri" }
  # Host allowlist: tampered latest.json must not point at an arbitrary host.
  $allowed = @(
    "hackme.tech", "www.hackme.tech", "dl.hackme.tech", "github.com",
    "objects.githubusercontent.com", "release-assets.githubusercontent.com"
  )
  $hostName = ([uri]$Uri).Host.ToLowerInvariant()
  if ($allowed -notcontains $hostName) { throw "non-allowlisted download host: $hostName" }
  $curl = Get-Command curl.exe -ErrorAction SilentlyContinue
  if ($curl) {
    # Do not use $args (automatic variable); splat a dedicated array.
    # Recheck the final host: -L follows redirects off the allowlist.
    $curlArgs = @("-fsSL", "--proto", "=https", "--proto-redir", "=https", "--connect-timeout", "20", "--max-time", "$TimeoutSec", "-o", $OutFile, "-w", "%{url_effective}", $Uri)
    $effective = & $curl.Source @curlArgs
    if ($LASTEXITCODE -ne 0) { throw "curl exit $LASTEXITCODE" }
    $finalHost = ([uri]([string]$effective).Trim()).Host.ToLowerInvariant()
    if ($allowed -notcontains $finalHost) { throw "non-allowlisted redirect host: $finalHost" }
    return
  }
  Invoke-WebRequest -Uri $Uri -OutFile $OutFile -UseBasicParsing -TimeoutSec $TimeoutSec
  $finalHost = ([uri]$Uri).Host.ToLowerInvariant()
  if ($allowed -notcontains $finalHost) { throw "non-allowlisted download host: $finalHost" }
}

function Get-DirectMirrorUrls([string]$Url, [string]$Mirror) {
  $out = @()
  foreach ($u in @($Url, $Mirror)) {
    if (-not $u) { continue }
    if ($u -like "https://hackme.tech/*") {
      $out += ("https://dl.hackme.tech/" + $u.Substring("https://hackme.tech/".Length))
    } elseif ($u -like "https://www.hackme.tech/*") {
      $out += ("https://dl.hackme.tech/" + $u.Substring("https://www.hackme.tech/".Length))
    }
  }
  return $out
}

if (-not $InstallDir) {
  if ($PSScriptRoot -and (Test-Path (Join-Path $PSScriptRoot "hackme.exe"))) {
    $InstallDir = $PSScriptRoot
  } elseif (Test-Path (Join-Path $env:LOCALAPPDATA "HackMe\hackme.exe")) {
    # Inno Setup default: {localappdata}\HackMe (PrivilegesRequired=lowest)
    $InstallDir = Join-Path $env:LOCALAPPDATA "HackMe"
  } elseif (Test-Path (Join-Path $env:ProgramFiles "HackMe\hackme.exe")) {
    $InstallDir = Join-Path $env:ProgramFiles "HackMe"
  } else {
    $InstallDir = $PSScriptRoot
  }
}
$InstallDir = $InstallDir.Trim().Trim('"').TrimEnd([char]'\', '/')
$InstallDir = (Resolve-Path -LiteralPath $InstallDir).Path
Log "install_dir=$InstallDir dry_run=$DryRun"

function Restore-InterruptedUpdate {
  $marker = Join-Path $InstallDir ".hackme-update-in-progress"
  if (-not (Test-Path -LiteralPath $marker)) { return }
  $backup = (Get-Content -LiteralPath $marker -Raw).Trim()
  if (-not $backup -or -not (Test-Path -LiteralPath $backup)) {
    throw "interrupted update marker has no backup"
  }
  Log "restoring interrupted update from $backup"
  Get-ChildItem -LiteralPath $backup -File | ForEach-Object {
    Copy-Item -LiteralPath $_.FullName -Destination (Join-Path $InstallDir $_.Name) -Force
  }
  Remove-Item -LiteralPath $marker -Force
  Log "interrupted update restored"
}
Restore-InterruptedUpdate

# Portable zip trees have no Inno uninstaller - update in place via windows_zip.
# Setup installs get windows_installer (preserves env via Inno).
if (-not $PreferZip -and -not (Test-Path -LiteralPath (Join-Path $InstallDir "unins000.exe"))) {
  $PreferZip = $true
  Log "portable install (no unins000.exe) - preferring windows_zip"
}

$urls = @()
if ($LatestUrl) { $urls += $LatestUrl }
  $urls += @(
  "https://hackme.tech/dist/latest.json",
  "https://dl.hackme.tech/dist/latest.json",
  "https://github.com/jokeez/hackme/releases/latest/download/latest.json"
)

$tmp = Join-Path $env:TEMP ("hackme-update-" + [guid]::NewGuid().ToString("n"))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  $latestFile = Join-Path $tmp "latest.json"
  $ok = $false
  $fetchedFrom = ""
  foreach ($u in $urls) {
    try {
      Log "fetch $u"
      Download-Url -Uri $u -OutFile $latestFile -TimeoutSec 60
      $ok = $true
      $fetchedFrom = $u
      break
    } catch {
      Log "miss: $u"
    }
  }
  if (-not $ok) { throw "could not fetch latest.json" }

  # SEC-STABLE-01: ed25519 detached sig over latest.json.
  # Prefer the shipped helper. Stock Windows has no openssl.
  function Resolve-UpdatePubKey {
    if ($env:HACKME_UPDATE_PUBKEY -and (Test-Path -LiteralPath $env:HACKME_UPDATE_PUBKEY)) {
      return $env:HACKME_UPDATE_PUBKEY
    }
    $cands = @(
      (Join-Path $PSScriptRoot "hackme_update_ed25519.pub.pem"),
      (Join-Path $InstallDir "hackme_update_ed25519.pub.pem")
    )
    foreach ($c in $cands) {
      if ($c -and (Test-Path -LiteralPath $c)) { return $c }
    }
    return $null
  }
  function Verify-LatestEd25519Sig([string]$JsonPath, [string]$BaseUrl) {
    if ($SigMode -eq "off") {
      Log "ed25519 sig verify off (HACKME_UPDATE_SIG_MODE=off)"
      return
    }
    $helper = $null
    foreach ($cand in @(
      (Join-Path $InstallDir "hackme-update-verify.exe"),
      (Join-Path $PSScriptRoot "hackme-update-verify.exe"),
      (Join-Path $InstallDir "hackme-update-verify"),
      (Join-Path $PSScriptRoot "hackme-update-verify")
    )) {
      if ($cand -and (Test-Path -LiteralPath $cand)) { $helper = $cand; break }
    }
    $openssl = Get-Command openssl.exe -ErrorAction SilentlyContinue
    if (-not $openssl) { $openssl = Get-Command openssl -ErrorAction SilentlyContinue }
    $node = $null
    foreach ($cand in @(
      (Join-Path $InstallDir "hackme.exe"),
      (Join-Path $PSScriptRoot "hackme.exe"),
      (Join-Path $InstallDir "hackme"),
      (Join-Path $PSScriptRoot "hackme")
    )) {
      if ($cand -and (Test-Path -LiteralPath $cand)) { $node = $cand; break }
    }
    if (-not $helper -and -not $openssl -and -not $node) {
      if ($SigMode -eq "require") { throw "hackme-update-verify, hackme, or openssl required to verify ed25519 latest.json.sig" }
      Log "WARN: no signature verifier - cannot verify ed25519 latest.json.sig"
      return
    }
    $pub = Resolve-UpdatePubKey
    if (-not $pub) {
      if ($SigMode -eq "require") { throw "ed25519 pubkey missing (ship hackme_update_ed25519.pub.pem)" }
      Log "WARN: ed25519 pubkey missing - skipping latest.json.sig verify"
      return
    }
    $sigPath = Join-Path $tmp "latest.json.sig"
    $gotSig = $false
    if ($BaseUrl -like "file://*") {
      $src = ($BaseUrl -replace "^file:///", "" -replace "^file://", "") + ".sig"
      if (Test-Path -LiteralPath $src) {
        Copy-Item $src $sigPath -Force
        $gotSig = $true
      }
    } else {
      try {
        Download-Url -Uri ($BaseUrl + ".sig") -OutFile $sigPath -TimeoutSec 30
        $gotSig = $true
      } catch { $gotSig = $false }
    }
    if (-not $gotSig -or -not (Test-Path -LiteralPath $sigPath) -or ((Get-Item $sigPath).Length -le 0)) {
      if ($SigMode -eq "require") { throw "latest.json.sig missing (HACKME_UPDATE_SIG_MODE=require)" }
      Log "WARN: latest.json.sig missing - L1 feed unsigned (sha256 still enforced)"
      return
    }
    $verified = $false
    if ($helper) {
      & $helper @("-pubkey", $pub, "-in", $JsonPath, "-sig", $sigPath) | Out-Null
      $verified = ($LASTEXITCODE -eq 0)
    } elseif ($node) {
      & $node @("-verify-update-sig", "-pubkey", $pub, "-in", $JsonPath, "-sig", $sigPath) | Out-Null
      $verified = ($LASTEXITCODE -eq 0)
    } else {
      & $openssl.Source @("pkeyutl", "-verify", "-pubin", "-inkey", $pub, "-rawin", "-in", $JsonPath, "-sigfile", $sigPath) 2>$null | Out-Null
      $verified = ($LASTEXITCODE -eq 0)
    }
    if ($verified) {
      Log "ed25519 latest.json.sig ok"
      return
    }
    if ($SigMode -eq "require") { throw "ed25519 latest.json.sig verify failed (fail-closed)" }
    Log "WARN: ed25519 latest.json.sig verify failed - continuing (HACKME_UPDATE_SIG_MODE=warn)"
  }
  Verify-LatestEd25519Sig -JsonPath $latestFile -BaseUrl $fetchedFrom

  $latest = Get-Content -Raw $latestFile | ConvertFrom-Json
  if ($latest.schema -ne "hackme.release.latest.v1") {
    throw "unsupported schema: $($latest.schema)"
  }
  # Soft refuse if min_updater too high
  if ($latest.min_updater -and [int]$latest.min_updater -gt 1) {
    # Protocol 1 ships with this script; bump when breaking latest.json changes land.
    $localUpdater = 1
    if ([int]$latest.min_updater -gt $localUpdater) {
      throw "updater protocol too old (local=$localUpdater need>=$($latest.min_updater)) - re-download update_hackme_miner.ps1"
    }
  }
  $remote = [string]$latest.version
  Log "remote=$remote"

  function Get-HackmeLocalVersion {
    $exe = Join-Path $InstallDir "hackme.exe"
    if (Test-Path -LiteralPath $exe) {
      $line = & $exe --version 2>$null | Select-Object -First 1
      if ($line -match '([0-9]+\.[0-9]+\.[0-9]+[^ \r\n]*)') { return $Matches[1] }
    }
    $info = Join-Path $InstallDir "BUILD_INFO.txt"
    if (Test-Path -LiteralPath $info) {
      $verLine = Get-Content -LiteralPath $info | Where-Object { $_ -like "version=*" } | Select-Object -First 1
      if ($verLine) { return $verLine.Substring(8).Trim() }
    }
    return ""
  }
  function Compare-HackmeVersion([string]$Left, [string]$Right) {
    function Split-HackmeVersion([string]$v) {
      $rc = 1000000
      if ($v -match '^([0-9]+)\.([0-9]+)\.([0-9]+)(?:-rc([0-9]+))?') {
        if ($Matches[4]) { $rc = [int]$Matches[4] }
        return @([int]$Matches[1], [int]$Matches[2], [int]$Matches[3], $rc)
      }
      return @(0, 0, 0, 0)
    }
    $a = Split-HackmeVersion $Left
    $b = Split-HackmeVersion $Right
    for ($i = 0; $i -lt 4; $i++) {
      if ($a[$i] -lt $b[$i]) { return -1 }
      if ($a[$i] -gt $b[$i]) { return 1 }
    }
    return 0
  }
  $local = Get-HackmeLocalVersion
  Log "local=$local"
  if ($local -and $local -eq $remote -and -not $Force) {
    Log "already up to date ($local) - nothing to do"
    exit 0
  }
  if ($local -and -not $Force -and (Compare-HackmeVersion $local $remote) -gt 0) {
    Log "local $local is newer than latest.json $remote - nothing to do (FORCE=1 to reinstall)"
    exit 0
  }

  $plat = $null
  if (-not $PreferZip) {
    $plat = $latest.platforms | Where-Object { $_.id -eq "windows_installer" } | Select-Object -First 1
  }
  if (-not $plat) {
    $plat = $latest.platforms | Where-Object { $_.id -eq "windows_zip" } | Select-Object -First 1
  }
  if (-not $plat) { throw "no windows platform in latest.json" }
  # file comes from remote JSON: bare archive name only (Join-Path would honour ..\ or rooted paths).
  if ([string]$plat.file -notmatch '^[A-Za-z0-9._+-]+$' -or ([string]$plat.file).StartsWith('.')) { throw "latest.json: bad file name" }

  if ($plat.kind -eq "installer") {
    Log "installer payload detected: $($plat.file)"
    Log "Windows Setup self-update: download + run installer (keeps env if you installed via Setup)."
    $arch = Join-Path $tmp $plat.file
    $dlOk = $false
    foreach ($u in @($plat.url, $plat.mirror_url) + @(Get-DirectMirrorUrls $plat.url $plat.mirror_url)) {
      if (-not $u) { continue }
      try {
        Log "download $u"
        Download-Url -Uri $u -OutFile $arch -TimeoutSec 600
        $dlOk = $true
        break
      } catch { Log "download miss" }
    }
    if (-not $dlOk) { throw "download failed" }
    $hash = (Get-FileHash -Algorithm SHA256 -Path $arch).Hash.ToLowerInvariant()
    if ($hash -ne $plat.sha256.ToLowerInvariant()) {
      throw "SHA256 mismatch got=$hash want=$($plat.sha256)"
    }
    Log "sha256 ok"
    if ($DryRun) {
      Log "DRY-RUN would launch installer: $arch"
      exit 0
    }
    $installRoot = [IO.Path]::GetFullPath($InstallDir).TrimEnd('\') + '\'
    Get-Process -Name "hackme","workerpoh","workerpoh-opencl","workerfuzz" -ErrorAction SilentlyContinue | ForEach-Object {
      $path = $null
      try { $path = $_.Path } catch { $path = $null }
      if ($path -and ([IO.Path]::GetFullPath($path)).StartsWith($installRoot, [StringComparison]::OrdinalIgnoreCase)) {
        Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
      }
    }
    Log "starting installer silent dir=$InstallDir"
    $setupArgs = @("/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/DIR=`"$InstallDir`"")
    $p = Start-Process -FilePath $arch -ArgumentList $setupArgs -Wait -PassThru
    if ($p -and $p.ExitCode -ne 0) {
      throw "installer exited $($p.ExitCode)"
    }
    Log "OK installer finished - verify version in dashboard"
    exit 0
  }

  # ZIP path - replace binaries in InstallDir
  $arch = Join-Path $tmp $plat.file
  $dlOk = $false
  foreach ($u in @($plat.url, $plat.mirror_url) + @(Get-DirectMirrorUrls $plat.url $plat.mirror_url)) {
    if (-not $u) { continue }
    try {
      Log "download $u"
      Download-Url -Uri $u -OutFile $arch -TimeoutSec 600
      $dlOk = $true
      break
    } catch { Log "download miss" }
  }
  if (-not $dlOk) { throw "download failed" }
  $hash = (Get-FileHash -Algorithm SHA256 -Path $arch).Hash.ToLowerInvariant()
  if ($hash -ne $plat.sha256.ToLowerInvariant()) {
    throw "SHA256 mismatch"
  }
  Log "sha256 ok"

  $extract = Join-Path $tmp "extract"
  New-Item -ItemType Directory -Path $extract | Out-Null
  Expand-Archive -Path $arch -DestinationPath $extract -Force
  $payload = Get-ChildItem -Path $extract -Recurse -Filter "hackme.exe" | Select-Object -First 1
  if (-not $payload) { throw "hackme.exe not found in zip" }
  $payloadDir = $payload.Directory.FullName

  if ($DryRun) {
    Log "DRY-RUN would copy from $payloadDir -> $InstallDir"
    exit 0
  }

  $prev = Join-Path $InstallDir ("previous\" + (Get-Date -Format "yyyyMMddTHHmmssZ"))
  New-Item -ItemType Directory -Path $prev -Force | Out-Null
  foreach ($name in @(
    "hackme.exe", "workerpoh.exe", "workerpoh-opencl.exe", "workerfuzz.exe", "minersign.exe", "fleetplan.exe",
    "hackme-update-verify.exe", "hackme-wasm-check.exe", "hackme_update_ed25519.pub.pem",
    "update_hackme_miner.ps1", "watchdog_pool_worker.bat"
  )) {
    $src = Join-Path $InstallDir $name
    if (Test-Path $src) { Copy-Item $src $prev -Force }
  }

  # Stop only processes whose executable lives in this install. A side-by-side
  # update must not kill the miner already listening on this machine.
  $installRoot = [IO.Path]::GetFullPath($InstallDir).TrimEnd('\') + '\'
  Get-Process -Name "hackme","workerpoh","workerpoh-opencl","workerfuzz" -ErrorAction SilentlyContinue | ForEach-Object {
    $path = $null
    try { $path = $_.Path } catch { $path = $null }
    if ($path -and ([IO.Path]::GetFullPath($path)).StartsWith($installRoot, [StringComparison]::OrdinalIgnoreCase)) {
      Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
    }
  }

  Set-Content -LiteralPath (Join-Path $InstallDir ".hackme-update-in-progress") -Value $prev -Encoding ASCII
  try {
  foreach ($name in @(
    "hackme.exe", "workerpoh.exe", "workerfuzz.exe", "minersign.exe", "fleetplan.exe", "workerpoh-opencl.exe",
    "hackme-update-verify.exe", "hackme-wasm-check.exe", "hackme_update_ed25519.pub.pem",
    "update_hackme_miner.ps1", "update_hackme_miner.bat",
    "write_hackme_env.ps1", "start_hackme_orders.bat", "start_hackme_miner.bat",
    "watchdog_pool_worker.bat", "start_hackme_desktop_mode.bat"
  )) {
    $src = Join-Path $payloadDir $name
    if (Test-Path $src) {
      Copy-Item $src (Join-Path $InstallDir $name) -Force
      Log "installed $name"
    }
  }
  if ($env:HACKME_UPDATE_TEST_FAIL_AFTER_REPLACE -eq "1") {
    throw "test interrupt after replace"
  }

  foreach ($keep in @("hackme.env", ".env", "data", "logs", "pool.miner.token")) {
    if (Test-Path (Join-Path $InstallDir $keep)) { Log "preserved: $keep" }
  }

  @"
version=$remote
updated_utc=$((Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ"))
"@ | Set-Content -Path (Join-Path $InstallDir "BUILD_INFO.txt") -Encoding ASCII

  Remove-Item -LiteralPath (Join-Path $InstallDir ".hackme-update-in-progress") -Force -ErrorAction SilentlyContinue
  Log "OK updated -> $remote (backup $prev)"
  } catch {
    Restore-InterruptedUpdate
    throw
  }
}
finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
