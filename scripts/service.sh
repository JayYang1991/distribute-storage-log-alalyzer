#!/usr/bin/env bash

# Timestamp human messages only; keep captured values and generated files raw.
log_message() {
    local console_message console_line
    console_message=$(builtin echo "$@")
    while IFS= read -r console_line; do
        builtin printf '[%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$console_line"
    done <<< "$console_message"
}
# 分布式系统日志分析系统 服务控制脚本 (适用于任意 Linux 发行版，无 systemd 亦可运行)

if [ -f "$(dirname "$0")/bin/dist-log-analyzer" ]; then
    BASE_DIR="$(cd "$(dirname "$0")" && pwd)"
else
    BASE_DIR="$(cd "$(dirname "$0")/.." && pwd)"
fi
BIN="$BASE_DIR/bin/dist-log-analyzer"
PID_FILE="$BASE_DIR/run/service.pid"
LOG_FILE="$BASE_DIR/logs/service.log"
CONF_FILE="$BASE_DIR/conf/config.json"

mkdir -p "$BASE_DIR/run" "$BASE_DIR/logs" "$BASE_DIR/data"

ROLE="${1:-manager}"
ACTION="${2:-status}"

# 如果第一个参数是动作指令 start/stop/restart/status/enable/disable
if [[ "$ROLE" =~ ^(start|stop|restart|status|enable|disable)$ ]]; then
    ACTION="$ROLE"
    ROLE="manager"
fi

get_pid() {
    if [ -f "$PID_FILE" ]; then
        cat "$PID_FILE"
    else
        pgrep -f "$BIN $ROLE" | head -n 1
    fi
}

start_service() {
    PID=$(get_pid)
    if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
        log_message "[INFO] 服务已经在运行中 (PID: $PID)"
        return 0
    fi

    log_message "[INFO] 正在启动分布式日志分析系统 [$ROLE 组件]..."
    if [ "$ROLE" == "manager" ]; then
        nohup "$BIN" manager --data-dir="$BASE_DIR/data" </dev/null >> "$LOG_FILE" 2>&1 &
    else
        nohup "$BIN" worker --data-dir="$BASE_DIR/data" </dev/null >> "$LOG_FILE" 2>&1 &
    fi

    NEW_PID=$!
    disown $NEW_PID 2>/dev/null || true
    echo "$NEW_PID" > "$PID_FILE"
    sleep 1

    if kill -0 "$NEW_PID" 2>/dev/null; then
        log_message "[OK] 服务启动成功！(PID: $NEW_PID)"
        log_message "[OK] 查看日志: $LOG_FILE"
    else
        log_message "[ERROR] 服务启动失败，请检查日志: $LOG_FILE"
        exit 1
    fi
}

stop_service() {
    PID=$(get_pid)
    if [ -z "$PID" ] || ! kill -0 "$PID" 2>/dev/null; then
        log_message "[INFO] 服务未在运行"
        rm -f "$PID_FILE"
        return 0
    fi

    log_message "[INFO] 正在停止服务 (PID: $PID)..."
    kill "$PID" 2>/dev/null || true
    
    # 等待优雅停止
    for i in {1..10}; do
        if ! kill -0 "$PID" 2>/dev/null; then
            break
        fi
        sleep 0.5
    done

    if kill -0 "$PID" 2>/dev/null; then
        log_message "[WARN] 正在强制停止..."
        kill -9 "$PID" 2>/dev/null || true
    fi

    rm -f "$PID_FILE"
    log_message "[OK] 服务已停止"
}

status_service() {
    PID=$(get_pid)
    if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
        log_message "[OK] 服务正常运行中 (PID: $PID, Role: $ROLE)"
    else
        log_message "[INFO] 服务当前处于停止状态"
    fi
}

enable_service() {
    if command -v systemctl >/dev/null 2>&1; then
        if [ "$ROLE" == "manager" ]; then
            if [ -f "/etc/systemd/system/dist-log-manager.service" ]; then
                systemctl enable dist-log-manager.service
                log_message "[OK] 已启用 dist-log-manager.service 开机自动拉起"
            else
                log_message "[WARN] /etc/systemd/system/dist-log-manager.service 不存在，请先运行 install.sh 安装服务"
            fi
        else
            matched=0
            for svc in /etc/systemd/system/dist-log-worker-*.service; do
                if [ -f "$svc" ]; then
                    s_name=$(basename "$svc")
                    systemctl enable "$s_name"
                    log_message "[OK] 已启用 $s_name 开机自动拉起"
                    matched=1
                fi
            done
            if [ $matched -eq 0 ]; then
                log_message "[WARN] 未发现 Worker 相关 systemd 服务文件"
            fi
        fi
    else
        log_message "[WARN] 当前环境未安装或不支持 systemctl，无法设置 systemd 开机自启"
    fi
}

disable_service() {
    if command -v systemctl >/dev/null 2>&1; then
        if [ "$ROLE" == "manager" ]; then
            if [ -f "/etc/systemd/system/dist-log-manager.service" ]; then
                systemctl disable dist-log-manager.service
                log_message "[OK] 已禁用 dist-log-manager.service 开机自启"
            else
                log_message "[WARN] /etc/systemd/system/dist-log-manager.service 不存在"
            fi
        else
            matched=0
            for svc in /etc/systemd/system/dist-log-worker-*.service; do
                if [ -f "$svc" ]; then
                    s_name=$(basename "$svc")
                    systemctl disable "$s_name"
                    log_message "[OK] 已禁用 $s_name 开机自启"
                    matched=1
                fi
            done
            if [ $matched -eq 0 ]; then
                log_message "[WARN] 未发现 Worker 相关 systemd 服务文件"
            fi
        fi
    else
        log_message "[WARN] 当前环境未安装或不支持 systemctl"
    fi
}

case "$ACTION" in
    start)
        start_service
        ;;
    stop)
        stop_service
        ;;
    restart)
        stop_service
        start_service
        ;;
    status)
        status_service
        ;;
    enable)
        enable_service
        ;;
    disable)
        disable_service
        ;;
    *)
        log_message "使用方法: $0 [manager|worker] {start|stop|restart|status|enable|disable}"
        exit 1
        ;;
esac
