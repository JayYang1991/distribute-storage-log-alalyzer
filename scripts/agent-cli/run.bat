@echo off
chcp 65001 >nul
setlocal
cd /d "%~dp0"

if exist "config.json" goto has_config
if not exist "config.example.json" goto has_config

call echo [%date% %time%] [Agent-CLI] config.json not found. Initializing from config.example.json...
copy /y "config.example.json" "config.json" >nul

:has_config
call echo [%date% %time%] [Agent-CLI] Running in foreground. Press Ctrl+C to stop.
call echo [%date% %time%]
agent-cli.exe run
pause
