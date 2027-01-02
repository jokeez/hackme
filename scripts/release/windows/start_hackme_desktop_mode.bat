@echo off
setlocal EnableExtensions EnableDelayedExpansion
cd /d "%~dp0"
title HackMe Desktop Mode

set "APP_DIR=%~dp0"
set "ENV_FILE=%APP_DIR%.env.desktop.windows"
set "PID_FILE=%APP_DIR%logs\desktop\node.pid"
set "LOG_FILE=%APP_DIR%logs\desktop\node.log"

if not exist "%APP_DIR%logs\desktop" mkdir "%APP_DIR%logs\desktop" >nul 2>&1

if /I not "%SKIP_TOOLCHAINS%"=="1" (
  if exist "%APP_DIR%install_from_code_toolchains.bat" (
    call "%APP_DIR%install_from_code_toolchains.bat" >nul 2>&1
  ) else if exist "%APP_DIR%install_from_code_toolchains.ps1" (
    powershell -NoProfile -ExecutionPolicy Bypass -File "%APP_DIR%install_from_code_toolchains.ps1" -AppDir "%APP_DIR%" >nul 2>&1
  )
)
if exist "%APP_DIR%.hackme-toolchains.env" (
  for /f "usebackq tokens=1,* delims==" %%A in ("%APP_DIR%.hackme-toolchains.env") do (
    if /I "%%A"=="PATH" set "PATH=%%B;%PATH%"
  )
)

if not exist "%APP_DIR%hackme.exe" (
  echo ERROR: hackme.exe not found in this folder.
  pause
  exit /b 1
)

if not exist "%ENV_FILE%" (
  for /f "usebackq delims=" %%i in (`powershell -NoProfile -Command "$b=New-Object byte[] 24; [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($b); ($b|ForEach-Object ToString x2) -join ''"`) do set "GEN_TOKEN=%%i"
  > "%ENV_FILE%" (
    echo HACKME_BIND_ADDR=127.0.0.1:8080
    echo HACKME_ADMIN_TOKEN=!GEN_TOKEN!
    echo HACKME_REQUIRE_ADMIN_TOKEN=1
    echo HACKME_DESKTOP_MODE=1
    echo DESKTOP_PROFILE=worker
    echo HACKME_PUBLIC_AUTHORITY_BASE=https://hackme.tech
    echo HACKME_CANONICAL_CHAIN_URL=https://hackme.tech
  )
  echo Created %ENV_FILE% with generated admin token.
)

rem usebackq + quoted path required (Program Files / spaces). Skip comments.
for /f "usebackq tokens=1,* delims==" %%A in ("%ENV_FILE%") do (
  set "_k=%%~A"
  if defined _k if not "!_k:~0,1!"=="#" (
    set "%%~A=%%~B"
  )
)
if "!HACKME_ADMIN_TOKEN!"=="" (
  echo ERROR: HACKME_ADMIN_TOKEN missing in %ENV_FILE%
  echo Delete that file and re-run this script to regenerate a token.
  pause
  exit /b 1
)

echo Starting HackMe Desktop Mode...
rem Browser after bind (same folder as node -- see HACKME_WORKING_DIR / exe chdir in hackme.exe)
start "hackme-browser-delay" cmd /c "timeout /t 3 /nobreak >nul && (if exist data\desktop_bootstrap.secret (for /f \"usebackq delims=\" %%S in (data\desktop_bootstrap.secret) do start http://127.0.0.1:8080/?hm_boot=%%S#mining) else start http://127.0.0.1:8080/#mining)"

rem Foreground node (same as Miner/Orders) -- nested cmd /c + \"log\" breaks on VirtualBox paths
echo Dashboard: http://127.0.0.1:8080
echo Log: %LOG_FILE%
echo.
echo Keep this window open while the node runs. Close when finished.
echo.
cd /d "%APP_DIR%"
hackme.exe
set "EC=%ERRORLEVEL%"
if not "%EC%"=="0" (
  echo Node exited with code %EC%. Check %LOG_FILE% if present.
  pause
)
exit /b %EC%
