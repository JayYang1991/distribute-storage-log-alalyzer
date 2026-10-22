@echo off
cd /d "%~dp0"
if not exist "config.json" if exist "config.example.json" (
    echo [Agent-CLI] config.json not found. Initializing from config.example.json...
    copy /y "config.example.json" "config.json" >nul
)
echo [Agent-CLI] Running in foreground. Press Ctrl+C to stop.
echo.
agent-cli.exe run
pause
