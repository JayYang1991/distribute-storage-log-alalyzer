@echo off
cd /d "%~dp0"
agent-cli.exe daemon status
call echo [%%date%% %%time%%]
pause
