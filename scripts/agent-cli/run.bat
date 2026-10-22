@echo off
cd /d "%~dp0"
echo [Agent-CLI] Running in foreground. Press Ctrl+C to stop.
echo.
agent-cli.exe run
pause
