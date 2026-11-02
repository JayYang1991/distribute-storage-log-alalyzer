#!/usr/bin/env bash

# Timestamp human messages only; keep captured values and generated files raw.
log_message() {
    local console_message console_line
    console_message=$(builtin echo "$@")
    while IFS= read -r console_line; do
        builtin printf '[%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$console_line"
    done <<< "$console_message"
}

set -e

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$SCRIPT_DIR"

ACTION="${1:-}"

if [ "$ACTION" == "-h" ] || [ "$ACTION" == "--help" ]; then
    echo "使用方法: $0 [选项]"
    echo ""
    echo "默认行为 (直接运行或无参数):"
    echo "  自动启动后台守护进程，并自动配置开机自启动 (无需额外参数)"
    echo ""
    echo "选项:"
    echo "  --disable-autostart, disable   关闭/移除开机自启动配置并停止服务"
    echo "  --status, status               查看运行状态与开机自启配置"
    echo "  -h, --help                     显示此帮助信息"
    exit 0
fi

if [ "$ACTION" == "--disable-autostart" ] || [ "$ACTION" == "disable" ]; then
    log_message "[Agent-CLI] 正在清理开机自启动配置..."
    removed=0
    if [ "${AGENT_CLI_DISABLE_SYSTEMD:-0}" != "1" ] && command -v systemctl >/dev/null 2>&1 && [ -d "/run/systemd/system" ]; then
        if [ -f "/etc/systemd/system/agent-cli.service" ]; then
            if [ "$(id -u)" -eq 0 ]; then
                systemctl disable --now agent-cli.service 2>/dev/null || true
                rm -f /etc/systemd/system/agent-cli.service
                systemctl daemon-reload 2>/dev/null || true
            elif sudo -n true 2>/dev/null; then
                sudo systemctl disable --now agent-cli.service 2>/dev/null || true
                sudo rm -f /etc/systemd/system/agent-cli.service
                sudo systemctl daemon-reload 2>/dev/null || true
            fi
            log_message "[Agent-CLI] ✔ 已移除 systemd 系统服务自启动项"
            removed=1
        fi
        if [ -f "$HOME/.config/systemd/user/agent-cli.service" ]; then
            systemctl --user disable --now agent-cli.service 2>/dev/null || true
            rm -f "$HOME/.config/systemd/user/agent-cli.service"
            systemctl --user daemon-reload 2>/dev/null || true
            log_message "[Agent-CLI] ✔ 已移除 systemd 用户服务自启动项"
            removed=1
        fi
    fi
    if [ "$(uname -s)" == "Darwin" ]; then
        PLIST="$HOME/Library/LaunchAgents/com.distlog.agent-cli.plist"
        if [ -f "$PLIST" ]; then
            launchctl unload -w "$PLIST" 2>/dev/null || true
            rm -f "$PLIST"
            log_message "[Agent-CLI] ✔ 已移除 macOS launchd 自启动项"
            removed=1
        fi
    fi
    if crontab -l 2>/dev/null | grep -F "$SCRIPT_DIR" | grep -Fq "start.sh"; then
        filtered_cron=$(crontab -l 2>/dev/null | awk -v dir="$SCRIPT_DIR" 'index($0, dir) && index($0, "start.sh") { next } { print }' | sed -e '/^[[:space:]]*$/d')
        if [ -n "$filtered_cron" ]; then
            printf '%s\n' "$filtered_cron" | crontab - 2>/dev/null || true
        else
            crontab -r 2>/dev/null || true
        fi
        log_message "[Agent-CLI] ✔ 已移除 crontab @reboot 自启动项"
        removed=1
    fi
    if [ $removed -eq 0 ]; then
        log_message "[Agent-CLI] 未发现已配置的开机自启动项"
    fi
    log_message "[Agent-CLI] 正在停止本地守护进程..."
    ./agent-cli daemon stop 2>/dev/null || true
    exit 0
fi

if [ "$ACTION" == "--status" ] || [ "$ACTION" == "status" ]; then
    ./status.sh
    exit 0
fi

# 2. 检查与初始化配置文件
if [ ! -f config.json ] && [ -f config.example.json ]; then
    log_message "[Agent-CLI] 未检测到 config.json，正在从 config.example.json 自动初始化..."
    cp config.example.json config.json
fi

if [ ! -f "./agent-cli" ]; then
    log_message "[Agent-CLI] [ERROR] 未在当前目录下找到 agent-cli 可执行文件！"
    exit 1
fi

# 3. 自动配置开机自启动
OS="$(uname -s)"
autostart_configured=false

if [ "$OS" == "Darwin" ]; then
    PLIST_DIR="$HOME/Library/LaunchAgents"
    PLIST_FILE="$PLIST_DIR/com.distlog.agent-cli.plist"
    mkdir -p "$PLIST_DIR" "$SCRIPT_DIR/state"
    cat > "$PLIST_FILE" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.distlog.agent-cli</string>
    <key>ProgramArguments</key>
    <array>
        <string>$SCRIPT_DIR/agent-cli</string>
        <string>run</string>
        <string>--config</string>
        <string>$SCRIPT_DIR/config.json</string>
    </array>
    <key>WorkingDirectory</key>
    <string>$SCRIPT_DIR</string>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>$SCRIPT_DIR/state/launchd.log</string>
    <key>StandardErrorPath</key>
    <string>$SCRIPT_DIR/state/launchd.err</string>
</dict>
</plist>
EOF
    launchctl unload "$PLIST_FILE" 2>/dev/null || true
    if launchctl load -w "$PLIST_FILE" 2>/dev/null; then
        log_message "[Agent-CLI] ✔ 开机自启动已就绪: macOS launchd ($PLIST_FILE)"
        autostart_configured=true
    fi
elif [ "${AGENT_CLI_DISABLE_SYSTEMD:-0}" != "1" ] && command -v systemctl >/dev/null 2>&1 && [ -d "/run/systemd/system" ]; then
    CURRENT_USER="$(id -un)"
    CURRENT_GROUP="$(id -gn 2>/dev/null || echo "$CURRENT_USER")"

    # A: 具备 root 权限或免密 sudo，首选安装系统级服务
    if [ "$(id -u)" -eq 0 ] || sudo -n true 2>/dev/null; then
        SVC_USER="$CURRENT_USER"
        if [ "$SVC_USER" == "root" ] && [ -n "${SUDO_USER:-}" ]; then
            SVC_USER="$SUDO_USER"
            CURRENT_GROUP="$(id -gn "$SVC_USER" 2>/dev/null || echo "$SVC_USER")"
        fi
        SERVICE_CONTENT="[Unit]
Description=Distributed Log Diagnosis Agent CLI
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
User=$SVC_USER
Group=$CURRENT_GROUP
WorkingDirectory=$SCRIPT_DIR
ExecStart=$SCRIPT_DIR/agent-cli run --config $SCRIPT_DIR/config.json
Restart=always
RestartSec=5
TimeoutStopSec=30
UMask=0077

[Install]
WantedBy=multi-user.target"

        tmp_svc="$(mktemp 2>/dev/null || echo "/tmp/agent-cli-service.$$.tmp")"
        echo "$SERVICE_CONTENT" > "$tmp_svc"
        systemd_installed=false
        if [ "$(id -u)" -eq 0 ]; then
            if mv "$tmp_svc" /etc/systemd/system/agent-cli.service 2>/dev/null && \
               chmod 644 /etc/systemd/system/agent-cli.service 2>/dev/null && \
               systemctl daemon-reload 2>/dev/null && \
               systemctl enable agent-cli.service >/dev/null 2>&1; then
                systemctl restart agent-cli.service >/dev/null 2>&1 || true
                systemd_installed=true
            else
                rm -f /etc/systemd/system/agent-cli.service 2>/dev/null || true
            fi
        else
            if sudo mv "$tmp_svc" /etc/systemd/system/agent-cli.service 2>/dev/null && \
               sudo chmod 644 /etc/systemd/system/agent-cli.service 2>/dev/null && \
               sudo systemctl daemon-reload 2>/dev/null && \
               sudo systemctl enable agent-cli.service >/dev/null 2>&1; then
                sudo systemctl restart agent-cli.service >/dev/null 2>&1 || true
                systemd_installed=true
            else
                sudo rm -f /etc/systemd/system/agent-cli.service 2>/dev/null || true
            fi
        fi
        rm -f "$tmp_svc" 2>/dev/null || true
        if [ "$systemd_installed" = true ]; then
            log_message "[Agent-CLI] ✔ 开机自启动已就绪: systemd 系统服务 (/etc/systemd/system/agent-cli.service)"
            autostart_configured=true
        fi
    # B: 普通用户，尝试安装 systemd 用户级服务
    elif systemctl --user list-units >/dev/null 2>&1; then
        USER_SVC_DIR="$HOME/.config/systemd/user"
        mkdir -p "$USER_SVC_DIR"
        cat > "$USER_SVC_DIR/agent-cli.service" <<EOF
[Unit]
Description=Distributed Log Diagnosis Agent CLI (User Service)
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
WorkingDirectory=$SCRIPT_DIR
ExecStart=$SCRIPT_DIR/agent-cli run --config $SCRIPT_DIR/config.json
Restart=always
RestartSec=5
TimeoutStopSec=30
UMask=0077

[Install]
WantedBy=default.target
EOF
        if systemctl --user daemon-reload 2>/dev/null && \
           systemctl --user enable agent-cli.service >/dev/null 2>&1; then
            systemctl --user restart agent-cli.service >/dev/null 2>&1 || true
            # 尝试开启驻留以支持开机未交互登录时拉起
            loginctl enable-linger "$CURRENT_USER" >/dev/null 2>&1 || true
            log_message "[Agent-CLI] ✔ 开机自启动已就绪: systemd 用户级服务 (~/.config/systemd/user/agent-cli.service)"
            autostart_configured=true
        else
            rm -f "$USER_SVC_DIR/agent-cli.service" 2>/dev/null || true
        fi
    fi
fi

# C: 若 systemd / launchd 均未配置成功，使用 crontab @reboot 保底
if [ "$autostart_configured" = false ] && command -v crontab >/dev/null 2>&1; then
    cron_cmd="@reboot cd \"$SCRIPT_DIR\" && ./start.sh >/dev/null 2>&1"
    cron_matches=$(crontab -l 2>/dev/null | grep -F "$SCRIPT_DIR" | grep -c "start.sh" || true)

    if [ "$cron_matches" -eq 1 ] && crontab -l 2>/dev/null | grep -Fxq "$cron_cmd"; then
        log_message "[Agent-CLI] ✔ 开机自启动已就绪: crontab (@reboot)"
        autostart_configured=true
    else
        existing_cron=$(crontab -l 2>/dev/null || true)
        filtered_cron=$(printf '%s\n' "$existing_cron" | awk -v dir="$SCRIPT_DIR" 'index($0, dir) && index($0, "start.sh") { next } { print }' | sed -e '/^[[:space:]]*$/d')
        if [ -n "$filtered_cron" ]; then
            new_cron=$(printf '%s\n%s\n' "$filtered_cron" "$cron_cmd")
        else
            new_cron=$(printf '%s\n' "$cron_cmd")
        fi
        printf '%s\n' "$new_cron" | crontab - 2>/dev/null || true
        if [ "$cron_matches" -gt 1 ]; then
            log_message "[Agent-CLI] ✔ 已清理 $cron_matches 条重复 crontab 任务，并重新配置单条自启项: crontab (@reboot)"
        else
            log_message "[Agent-CLI] ✔ 开机自启动已就绪: crontab (@reboot)"
        fi
        autostart_configured=true
    fi
fi

# 4. 如果当前未以 systemd/launchd 运行，则拉起守护进程
needs_daemon=true
if [ "$autostart_configured" = true ]; then
    sleep 1
    # 检查 systemd/launchd 是否已正常接管运行
    if ./agent-cli daemon status >/dev/null 2>&1; then
        needs_daemon=false
    fi
fi

if [ "$needs_daemon" = true ]; then
    log_message "[Agent-CLI] 启动后台守护进程 (daemon)..."
    ./agent-cli daemon start
fi

log_message
./agent-cli daemon status
