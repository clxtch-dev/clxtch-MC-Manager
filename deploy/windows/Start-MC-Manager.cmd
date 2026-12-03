@echo off
rem Copyright (c) 2026 clxtch.dev
setlocal
cd /d "%~dp0"
powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -File "%~dp0Start-Local.ps1" %*
if errorlevel 1 (
  echo.
  echo clxtch MC-Manager did not start. Review the message above.
  pause
  exit /b 1
)
