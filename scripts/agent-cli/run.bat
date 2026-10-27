@echo off
cd /d "%~dp0"
if not exist "config.json" if exist "config.example.json" (
    call echo [%%date%% %%time%%] [Agent-CLI] config.json not found. Initializing from config.example.json...
    copy /y "config.example.json" "config.json" >nul
)
call echo [%%date%% %%time%%] [Agent-CLI] Running in foreground. Press Ctrl+C to stop.
call echo [%%date%% %%time%%]
agent-cli.exe run
pause
