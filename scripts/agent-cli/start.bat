@echo off
cd /d "%~dp0"
if not exist "config.json" if exist "config.example.json" (
    call echo [%%date%% %%time%%] [Agent-CLI] config.json not found. Initializing from config.example.json...
    copy /y "config.example.json" "config.json" >nul
)
call echo [%%date%% %%time%%] [Agent-CLI] Starting background daemon...
agent-cli.exe daemon start
if %ERRORLEVEL% EQU 0 (
    call echo [%%date%% %%time%%] [Agent-CLI] Daemon started successfully.
    call echo [%%date%% %%time%%]
    agent-cli.exe daemon status
) else (
    call echo [%%date%% %%time%%] [Agent-CLI] Failed to start daemon.
)
call echo [%%date%% %%time%%]
pause
