@echo off
cd /d "%~dp0"
echo [Agent-CLI] Starting background daemon...
agent-cli.exe daemon start
if %ERRORLEVEL% EQU 0 (
    echo [Agent-CLI] Daemon started successfully.
    echo.
    agent-cli.exe daemon status
) else (
    echo [Agent-CLI] Failed to start daemon.
)
echo.
pause
