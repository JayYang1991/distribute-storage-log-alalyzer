@echo off
cd /d "%~dp0"
echo [Agent-CLI] Stopping daemon...
agent-cli.exe daemon stop
echo.
pause
