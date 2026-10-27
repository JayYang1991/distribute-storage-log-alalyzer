@echo off
cd /d "%~dp0"
call echo [%%date%% %%time%%] [Agent-CLI] Stopping daemon...
agent-cli.exe daemon stop
call echo [%%date%% %%time%%]
pause
