param(
    [Parameter(Mandatory = $true)]
    [string]$Version,
    [string]$IconPath = ""
)

$ErrorActionPreference = "Stop"
$scriptRoot = Split-Path -Parent $MyInvocation.MyCommand.Path
if ([string]::IsNullOrWhiteSpace($IconPath)) {
    $candidateLocal = Join-Path $scriptRoot "hackme.ico"
    $candidateRepo = "scripts/release/windows/hackme.ico"
    if (Test-Path $candidateLocal) {
        $IconPath = $candidateLocal
    } else {
        $IconPath = $candidateRepo
    }
}

$goversioninfo = Get-Command goversioninfo -ErrorAction SilentlyContinue
if (-not $goversioninfo) {
    Write-Host "[res] installing goversioninfo..."
    go install github.com/josephspurrier/goversioninfo/cmd/goversioninfo@latest
    $env:PATH += ";" + (go env GOPATH) + "\bin"
}

if (-not (Test-Path $IconPath)) {
    throw "Icon not found: $IconPath"
}

$templateLocal = Join-Path $scriptRoot "versioninfo.json.template"
$templateRepo = "scripts/release/windows/versioninfo.json.template"
$template = $templateRepo
if (Test-Path $templateLocal) {
    $template = $templateLocal
}
if (-not (Test-Path $template)) {
    throw "Template not found: $template"
}

$templateJson = Get-Content $template -Raw | ConvertFrom-Json
$core = ($Version -split "-", 2)[0]
$parts = @($core.Split("."))
while ($parts.Count -lt 4) { $parts += "0" }
$build = [int]$parts[3]
if ($Version -match "-rc(\d+)$") { $build = [int]$Matches[1] }
foreach ($slot in @("FileVersion", "ProductVersion")) {
    $templateJson.FixedFileInfo.$slot.Major = [int]$parts[0]
    $templateJson.FixedFileInfo.$slot.Minor = [int]$parts[1]
    $templateJson.FixedFileInfo.$slot.Patch = [int]$parts[2]
    $templateJson.FixedFileInfo.$slot.Build = $build
}
$templateJson.StringFileInfo.FileVersion = $Version
$templateJson.StringFileInfo.ProductVersion = $Version
$templateJson.IconPath = $IconPath.Replace("\", "/")

$outDir = Join-Path (Get-Location) "dist\windows-resources"
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
$tmp = Join-Path $outDir "versioninfo.generated.json"
$templateJson | ConvertTo-Json -Depth 8 | Set-Content -NoNewline $tmp -Encoding UTF8

Write-Host "[res] generating resource syso"
goversioninfo -64 -o "resource_windows_amd64.syso" $tmp

Write-Host "[res] done: resource_windows_amd64.syso"
