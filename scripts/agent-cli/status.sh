#!/usr/bin/env bash

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$SCRIPT_DIR"

if [ -f "./agent-cli" ]; then
    ./agent-cli daemon status
else
    echo "[Agent-CLI] 未检测到运行中的客户端进程 (未找到 agent-cli 可执行文件)"
fi

# 检查并输出开机自启配置状态
echo ""
autostart_found=0
if [ "${AGENT_CLI_DISABLE_SYSTEMD:-0}" != "1" ] && command -v systemctl >/dev/null 2>&1 && [ -d "/run/systemd/system" ]; then
    if systemctl is-enabled --quiet agent-cli.service 2>/dev/null; then
        echo "[Agent-CLI] 开机自启状态: ✔ 已启用 (systemd 系统服务: /etc/systemd/system/agent-cli.service)"
        autostart_found=1
    elif systemctl --user is-enabled --quiet agent-cli.service 2>/dev/null; then
        echo "[Agent-CLI] 开机自启状态: ✔ 已启用 (systemd 用户服务: ~/.config/systemd/user/agent-cli.service)"
        autostart_found=1
    fi
fi
if [ "$(uname -s)" == "Darwin" ]; then
    if [ -f "$HOME/Library/LaunchAgents/com.distlog.agent-cli.plist" ]; then
        echo "[Agent-CLI] 开机自启状态: ✔ 已启用 (macOS launchd: ~/Library/LaunchAgents/com.distlog.agent-cli.plist)"
        autostart_found=1
    fi
fi
if crontab -l 2>/dev/null | grep -F "$SCRIPT_DIR" | grep -Fq "start.sh"; then
    echo "[Agent-CLI] 开机自启状态: ✔ 已启用 (crontab: @reboot)"
    autostart_found=1
fi

if [ $autostart_found -eq 0 ]; then
    echo "[Agent-CLI] 开机自启状态: ❌ 未配置 (直接运行 ./start.sh 即可自动开启)"
fi
