@echo off
cd /d "%~dp0"
if not exist "config.json" if exist "config.example.json" (
    echo [Agent-CLI] config.json not found. Initializing from config.example.json...
    copy /y "config.example.json" "config.json" >nul
)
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
