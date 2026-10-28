@echo off
chcp 65001 >nul
setlocal
cd /d "%~dp0"
call echo [%date% %time%] [Agent-CLI] Querying client daemon status...
agent-cli.exe daemon status
call echo.

rem 检查自启状态
reg query "HKCU\Software\Microsoft\Windows\CurrentVersion\Run" /v "DistLogAgentCLI" >nul 2>&1
if %ERRORLEVEL% EQU 0 goto status_hkcu

powershell -NoProfile -Command "if (Get-Service -Name 'DistLogAgentCLI' -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }" >nul 2>&1
if %ERRORLEVEL% EQU 0 goto status_service

call echo [Agent-CLI] Autostart status: [DISABLED] (Double-click start.bat to enable)
goto status_end

:status_hkcu
call echo [Agent-CLI] Autostart status: [ENABLED] (HKCU Run)
goto status_end

:status_service
call echo [Agent-CLI] Autostart status: [ENABLED] (Windows Service: DistLogAgentCLI)

:status_end
call echo.
pause
