# Safe first hop off published rc20.
# The rc20 Windows updater does not verify latest.json.sig and stops every
# hackme process on the machine. This script verifies the feed, stops only this
# install, and runs the updater from the verified payload.
param(
  [string]$InstallDir = "",
  [string]$LatestUrl = $env:HACKME_LATEST_URL,
  [switch]$DryRun
)

$ErrorActionPreference = "Stop"
function Log([string]$m) { Write-Host "[hackme-hop] $m" }

if (-not $InstallDir) {
  if ($PSScriptRoot -and (Test-Path (Join-Path $PSScriptRoot "hackme.exe"))) {
    $InstallDir = $PSScriptRoot
  } elseif (Test-Path (Join-Path $env:LOCALAPPDATA "HackMe\hackme.exe")) {
    $InstallDir = Join-Path $env:LOCALAPPDATA "HackMe"
  } else {
    throw "pass -InstallDir"
  }
}
$InstallDir = (Resolve-Path -LiteralPath $InstallDir).Path
if (-not (Test-Path -LiteralPath (Join-Path $InstallDir "hackme.exe"))) {
  throw "no hackme.exe in $InstallDir"
}

$pub = $env:HACKME_UPDATE_PUBKEY
if (-not $pub -or -not (Test-Path -LiteralPath $pub)) {
  foreach ($cand in @(
    (Join-Path $PSScriptRoot "hackme_update_ed25519.pub.pem"),
    (Join-Path $PSScriptRoot "..\release\keys\hackme_update_ed25519.pub.pem"),
    (Join-Path $PSScriptRoot "..\..\scripts\release\keys\hackme_update_ed25519.pub.pem")
  )) {
    if ($cand -and (Test-Path -LiteralPath $cand)) { $pub = $cand; break }
  }
}
if (-not $pub) { throw "missing hackme_update_ed25519.pub.pem beside the hop script" }

$allowed = @(
  "hackme.tech", "www.hackme.tech", "dl.hackme.tech", "github.com",
  "objects.githubusercontent.com", "release-assets.githubusercontent.com"
)
function Get-FeedFile([string]$Uri, [string]$OutFile) {
  if ($Uri -like "file://*") {
    Copy-Item ($Uri -replace "^file:///", "" -replace "^file://", "") $OutFile -Force
    return
  }
  if ($Uri -notlike "https://*") { throw "non-https download URL refused: $Uri" }
  $hostName = ([uri]$Uri).Host.ToLowerInvariant()
  if ($allowed -notcontains $hostName) { throw "non-allowlisted download host: $hostName" }
  $curl = Get-Command curl.exe -ErrorAction SilentlyContinue
  if (-not $curl) { throw "curl.exe required" }
  $effective = & $curl.Source @("-fsSL", "--proto", "=https", "--proto-redir", "=https", "--connect-timeout", "20", "--max-time", "60", "-o", $OutFile, "-w", "%{url_effective}", $Uri)
  if ($LASTEXITCODE -ne 0) { throw "curl exit $LASTEXITCODE" }
  $finalHost = ([uri]([string]$effective).Trim()).Host.ToLowerInvariant()
  if ($allowed -notcontains $finalHost) { throw "non-allowlisted redirect host: $finalHost" }
}

$tmp = Join-Path $env:TEMP ("hackme-hop-" + [guid]::NewGuid().ToString("n"))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  $latestFile = Join-Path $tmp "latest.json"
  $urls = @()
  if ($LatestUrl) { $urls += $LatestUrl }
  $urls += @(
    "https://dl.hackme.tech/dist/latest.json",
    "https://hackme.tech/dist/latest.json",
    "https://github.com/jokeez/hackme/releases/latest/download/latest.json"
  )
  $fetched = ""
  foreach ($u in $urls) {
    try {
      Log "fetch $u"
      Get-FeedFile -Uri $u -OutFile $latestFile
      $fetched = $u
      break
    } catch { Log "miss: $u" }
  }
  if (-not $fetched) { throw "could not fetch latest.json" }

  $sigPath = Join-Path $tmp "latest.json.sig"
  if ($fetched -like "file://*") {
    $src = ($fetched -replace "^file:///", "" -replace "^file://", "") + ".sig"
    if (-not (Test-Path -LiteralPath $src)) { throw "latest.json.sig missing" }
    Copy-Item $src $sigPath -Force
  } else {
    Get-FeedFile -Uri ($fetched + ".sig") -OutFile $sigPath
  }

  $verified = $false
  $node = Join-Path $InstallDir "hackme.exe"
  $helper = Join-Path $PSScriptRoot "hackme-update-verify.exe"
  if (-not (Test-Path -LiteralPath $helper)) { $helper = Join-Path $InstallDir "hackme-update-verify.exe" }
  if (Test-Path -LiteralPath $helper) {
    & $helper @("-pubkey", $pub, "-in", $latestFile, "-sig", $sigPath) | Out-Null
    $verified = ($LASTEXITCODE -eq 0)
  } elseif (Test-Path -LiteralPath $node) {
    & $node @("-verify-update-sig", "-pubkey", $pub, "-in", $latestFile, "-sig", $sigPath) | Out-Null
    $verified = ($LASTEXITCODE -eq 0)
  }
  if (-not $verified) {
    $openssl = Get-Command openssl.exe -ErrorAction SilentlyContinue
    if ($openssl) {
      & $openssl.Source @("pkeyutl", "-verify", "-pubin", "-inkey", $pub, "-rawin", "-in", $latestFile, "-sigfile", $sigPath) 2>$null | Out-Null
      $verified = ($LASTEXITCODE -eq 0)
    }
  }
  if (-not $verified) { throw "ed25519 latest.json.sig verify failed" }
  Log "ed25519 latest.json.sig ok"

  $latest = Get-Content -Raw $latestFile | ConvertFrom-Json
  $plat = $latest.platforms | Where-Object { $_.id -eq "windows_zip" } | Select-Object -First 1
  if (-not $plat) { throw "no windows_zip platform" }
  if ([string]$plat.file -notmatch '^[A-Za-z0-9._+-]+$' -or ([string]$plat.file).StartsWith('.')) { throw "bad file name" }
  $arch = Join-Path $tmp $plat.file
  $dlOk = $false
  foreach ($u in @($plat.url, $plat.mirror_url, ("https://dl.hackme.tech/dist/" + $plat.file))) {
    if (-not $u) { continue }
    try { Get-FeedFile -Uri $u -OutFile $arch; $dlOk = $true; break } catch { Log "download miss" }
  }
  if (-not $dlOk) { throw "download failed" }
  $hash = (Get-FileHash -Algorithm SHA256 -Path $arch).Hash.ToLowerInvariant()
  if ($hash -ne $plat.sha256.ToLowerInvariant()) { throw "SHA256 mismatch" }
  Log "sha256 ok"

  $extract = Join-Path $tmp "extract"
  Expand-Archive -Path $arch -DestinationPath $extract -Force
  $payloadUpdater = Get-ChildItem -Path $extract -Recurse -Filter "update_hackme_miner.ps1" | Select-Object -First 1
  if (-not $payloadUpdater) { throw "payload updater missing" }
  $payloadText = Get-Content -Raw -LiteralPath $payloadUpdater.FullName
  if ($payloadText -notmatch "ed25519 latest.json.sig") { throw "payload updater does not verify the feed" }

  if ($DryRun) {
    Log "DRY-RUN would hop $InstallDir with the payload updater"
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

  $env:HACKME_LATEST_URL = "file:///" + ($latestFile -replace "\\", "/")
  $env:HACKME_UPDATE_PUBKEY = $pub
  $env:HACKME_UPDATE_SIG_MODE = "require"
  & powershell -NoProfile -ExecutionPolicy Bypass -File $payloadUpdater.FullName -InstallDir $InstallDir -LatestUrl $env:HACKME_LATEST_URL -PreferZip -Force
  if ($LASTEXITCODE -ne 0) { throw "payload updater exited $LASTEXITCODE" }
  Log "hop finished"
}
finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
