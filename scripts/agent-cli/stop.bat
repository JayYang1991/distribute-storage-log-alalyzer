@echo off
chcp 65001 >nul
setlocal
cd /d "%~dp0"
call echo [%date% %time%] [Agent-CLI] Stopping client daemon...
agent-cli.exe daemon stop
powershell -NoProfile -Command "if (Get-Service -Name 'DistLogAgentCLI' -ErrorAction SilentlyContinue) { Stop-Service -Name 'DistLogAgentCLI' -ErrorAction SilentlyContinue; Write-Host '[Agent-CLI] Stopped DistLogAgentCLI Windows service' }" >nul 2>&1
call echo.
pause
