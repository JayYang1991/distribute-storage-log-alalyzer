@echo off
setlocal EnableDelayedExpansion
cd /d "%~dp0"

set "EXE_PATH=%~dp0agent-cli.exe"
set "CONFIG_PATH=%~dp0config.json"
set "EXAMPLE_CONFIG=%~dp0config.example.json"
set "REG_KEY=HKCU\Software\Microsoft\Windows\CurrentVersion\Run"
set "REG_NAME=DistLogAgentCLI"

rem 检查参数：禁用自启
if /i "%1"=="--disable-autostart" goto do_disable_autostart
if /i "%1"=="disable" goto do_disable_autostart
if /i "%1"=="-h" goto do_help
if /i "%1"=="--help" goto do_help

rem 初始化配置
if not exist "%CONFIG_PATH%" if exist "%EXAMPLE_CONFIG%" (
    call echo [%date% %time%] [Agent-CLI] config.json not found. Initializing from config.example.json...
    copy /y "%EXAMPLE_CONFIG%" "%CONFIG_PATH%" >nul
)

if not exist "%EXE_PATH%" (
    call echo [%date% %time%] [Agent-CLI] [ERROR] agent-cli.exe not found in %~dp0
    pause
    exit /b 1
)

rem 默认双击/直接运行：自动配置 Windows 当前用户开机自启 (注册表 Run 键，无需管理员权限)
call echo [%date% %time%] [Agent-CLI] Configuring automatic startup on system boot...
reg add "%REG_KEY%" /v "%REG_NAME%" /t REG_SZ /d "\"%EXE_PATH%\" daemon start" /f >nul 2>&1
if %ERRORLEVEL% EQU 0 (
    call echo [%date% %time%] [Agent-CLI] [OK] Autostart configured successfully (HKCU Run).
) else (
    call echo [%date% %time%] [Agent-CLI] [WARN] Failed to write autostart registry key.
)

rem 启动后台守护进程
call echo [%date% %time%] [Agent-CLI] Starting background daemon...
agent-cli.exe daemon start
if %ERRORLEVEL% EQU 0 (
    call echo [%date% %time%] [Agent-CLI] Daemon started successfully.
    call echo.
    agent-cli.exe daemon status
) else (
    call echo [%date% %time%] [Agent-CLI] Failed to start daemon.
)
call echo.
pause
goto :eof

:do_disable_autostart
call echo [%date% %time%] [Agent-CLI] Disabling autostart configuration...
reg delete "%REG_KEY%" /v "%REG_NAME%" /f >nul 2>&1
if %ERRORLEVEL% EQU 0 (
    call echo [%date% %time%] [Agent-CLI] [OK] Autostart registry key removed.
) else (
    call echo [%date% %time%] [Agent-CLI] [INFO] No autostart registry key found.
)
rem 尝试检查并停止 Windows 服务（若有安装）
powershell -NoProfile -Command "if (Get-Service -Name 'DistLogAgentCLI' -ErrorAction SilentlyContinue) { & sc.exe delete DistLogAgentCLI >$null; Write-Host '[Agent-CLI] [OK] DistLogAgentCLI Windows service uninstalled.' }" >nul 2>&1
call echo.
pause
goto :eof

:do_help
call echo Usage: start.bat [options]
call echo.
call echo Default (Double-click):
call echo   Starts the background daemon and automatically configures autostart on boot/login.
call echo.
call echo Options:
call echo   --disable-autostart, disable   Remove autostart on boot
call echo   -h, --help                     Show this help message
call echo.
pause
goto :eof
