#!/usr/bin/env bash

# Timestamp human messages only; keep captured values and generated files raw.
log_message() {
    local console_message console_line
    console_message=$(builtin echo "$@")
    while IFS= read -r console_line; do
        builtin printf '[%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$console_line"
    done <<< "$console_message"
}
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$SCRIPT_DIR"

log_message "[Agent-CLI] Stopping agent daemon..."

# 1. 尝试停止 systemd 服务（如果已安装并运行）
if command -v systemctl >/dev/null 2>&1 && [ -d "/run/systemd/system" ]; then
    if systemctl is-active --quiet agent-cli.service 2>/dev/null; then
        if [ "$(id -u)" -eq 0 ]; then
            systemctl stop agent-cli.service 2>/dev/null || true
        elif sudo -n true 2>/dev/null; then
            sudo systemctl stop agent-cli.service 2>/dev/null || true
        fi
    fi
    if systemctl --user is-active --quiet agent-cli.service 2>/dev/null; then
        systemctl --user stop agent-cli.service 2>/dev/null || true
    fi
fi

# 2. 尝试停止 launchd 服务 (macOS)
if [ "$(uname -s)" == "Darwin" ]; then
    PLIST="$HOME/Library/LaunchAgents/com.distlog.agent-cli.plist"
    if [ -f "$PLIST" ]; then
        launchctl stop com.distlog.agent-cli 2>/dev/null || true
    fi
fi

# 3. 停止本地 daemon 进程
if [ -f "./agent-cli" ]; then
    ./agent-cli daemon stop 2>/dev/null || true
fi
log_message "[Agent-CLI] Agent daemon stopped."
