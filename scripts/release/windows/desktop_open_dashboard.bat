@echo off
rem Open the local dashboard with the one-time bootstrap secret.
rem Usage: desktop_open_dashboard.bat BASE_URL DATA_DIR HASH
rem Never echo the secret or a URL that contains it.
setlocal EnableExtensions
set "BASE=%~1"
set "DATA=%~2"
set "HASH=%~3"
if "%BASE%"=="" set "BASE=http://127.0.0.1:8080"
if "%DATA%"=="" set "DATA=%HACKME_DATA_DIR%"
if "%DATA%"=="" set "DATA=%CD%\data"

powershell -NoProfile -ExecutionPolicy Bypass -Command ^
  "$base=$env:BASE; $data=$env:DATA; $hash=$env:HASH; if (-not $hash) { $hash='' };" ^
  "Get-ChildItem -LiteralPath $env:TEMP -Filter 'hackme-boot*.html' -ErrorAction SilentlyContinue | Where-Object { $_.LastWriteTime -lt (Get-Date).AddSeconds(-15) } | Remove-Item -Force -ErrorAction SilentlyContinue;" ^
  "$cands=@(); if ($data) { $cands += (Join-Path $data 'desktop_bootstrap.secret') };" ^
  "if ($env:HACKME_DATA_DIR) { $cands += (Join-Path $env:HACKME_DATA_DIR 'desktop_bootstrap.secret') };" ^
  "$cands += (Join-Path (Get-Location) 'data\desktop_bootstrap.secret');" ^
  "$secret=$null; foreach ($i in 1..20) { foreach ($c in $cands) { if ($c -and (Test-Path -LiteralPath $c)) { $secret=$c; break } }; if ($secret) { break }; Start-Sleep -Milliseconds 150 };" ^
  "$boot=''; if ($secret) { $boot=((Get-Content -LiteralPath $secret -Raw) -replace '\r|\n','').Trim() };" ^
  "if ($boot -match '^[0-9a-fA-F]{32,}$') {" ^
  "  $tramp=Join-Path $env:TEMP ('hackme-boot-' + [guid]::NewGuid().ToString('N') + '.html');" ^
  "  $dest=($base.TrimEnd('/') + '/');" ^
  "  $frag= if ($hash) { if ($hash.StartsWith('#')) { $hash } else { '#' + $hash } } else { '#' };" ^
  "  $html='<!doctype html><meta charset=\"utf-8\"><title>HackMe</title><script>(function(){var dest=' + ($dest | ConvertTo-Json) + ';var frag=' + ($frag | ConvertTo-Json) + ';var boot=' + ($boot | ConvertTo-Json) + ';if(boot){frag=(frag===\"#\"?\"#hm_boot=\"+boot:frag+\"&hm_boot=\"+boot);}location.replace(dest+frag);})();</script>';" ^
  "  Set-Content -LiteralPath $tramp -Value $html -Encoding UTF8;" ^
  "  Start-Process $tramp;" ^
  "  Start-Sleep -Seconds 2;" ^
  "  Remove-Item -LiteralPath $tramp -Force -ErrorAction SilentlyContinue;" ^
  "} else { if ($hash) { Start-Process ($base.TrimEnd('/') + '/' + $hash) } else { Start-Process ($base.TrimEnd('/') + '/') } }"

endlocal
exit /b 0
