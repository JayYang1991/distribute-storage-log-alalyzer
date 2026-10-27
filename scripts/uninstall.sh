#!/usr/bin/env bash

# Timestamp human messages only; keep captured values and generated files raw.
log_message() {
    local console_message console_line
    console_message=$(builtin echo "$@")
    while IFS= read -r console_line; do
        builtin printf '[%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$console_line"
    done <<< "$console_message"
}
# ==============================================================================
# 分布式系统日志分析系统 (Distributed System Log Analyzer)
# 一键卸载与环境清理脚本
# ==============================================================================

set -e

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

# 默认参数
INSTALL_DIR="/opt/dist-log-analyzer"
REMOVE_DATA=false
FORCE=false
ROLE=""

# 解析命令行参数
while [[ $# -gt 0 ]]; do
    case "$1" in
        --install-dir=*)
            INSTALL_DIR="${1#*=}"
            ;;
        --role=*)
            ROLE="${1#*=}"
            ;;
        --remove-data|--purge|-f)
            REMOVE_DATA=true
            ;;
        --force|-y)
            FORCE=true
            ;;
        -h|--help)
            log_message "分布式系统日志分析系统 一键卸载工具"
            log_message "使用方法: $0 [选项]"
            log_message ""
            log_message "选项说明:"
            log_message "  --install-dir=<目录>   指定程序安装路径 (默认: /opt/dist-log-analyzer)"
            log_message "  --role=manager|worker  仅卸载指定角色组件 (默认两者均检测清理)"
            log_message "  --purge, --remove-data 彻底清理所有数据目录 (包括用户日志、SQLite 数据库、解压文件)"
            log_message "  --force, -y            免交互静默强制卸载"
            log_message "  -h, --help             显示此帮助信息"
            log_message ""
            log_message "示例:"
            log_message "  sudo ./uninstall.sh                           # 安全卸载程序，默认保留数据"
            log_message "  sudo ./uninstall.sh --purge -y                # 静默彻底卸载，包括全部历史数据"
            log_message "  sudo ./uninstall.sh --install-dir=/opt/dist-log-analyzer-manager"
            exit 0
            ;;
        *)
            log_message "[WARN] 忽略未知参数: $1"
            ;;
    esac
    shift
done

log_message "=================================================================="
log_message "    分布式系统日志分析系统 (Distributed System Log Analyzer)     "
log_message "    一键快速卸载程序                                              "
log_message "=================================================================="
log_message "  ▶ 目标安装路径: $INSTALL_DIR"
log_message "  ▶ 彻底清理数据: $([ "$REMOVE_DATA" = true ] && echo "是 (数据将被删除)" || echo "否 (保留数据目录)")"
log_message "=================================================================="

# 1. 检查 root 权限
IS_ROOT=false
if [ "$(id -u)" -eq 0 ]; then
    IS_ROOT=true
else
    log_message "[WARN] 当前非 root 用户，如果服务以 root/systemd 注册，请使用 sudo ./uninstall.sh 执行"
fi

# 2. 交互确认
if [ "$FORCE" != true ]; then
    read -r -p "[$(date -u '+%Y-%m-%dT%H:%M:%SZ')] 确认要停止服务并卸载系统吗？[y/N] " confirm
    if [[ ! "$confirm" =~ ^[yY]([eE][sS])?$ ]]; then
        log_message "已取消卸载。"
        exit 0
    fi

    if [ "$REMOVE_DATA" != true ] && [ -d "$INSTALL_DIR/data" ]; then
        read -r -p "[$(date -u '+%Y-%m-%dT%H:%M:%SZ')] 是否同时删除数据目录 ($INSTALL_DIR/data) 及历史日志？[y/N] " del_data
        if [[ "$del_data" =~ ^[yY]([eE][sS])?$ ]]; then
            REMOVE_DATA=true
        fi
    fi
fi

# 3. 停止并注销 Systemd 守护服务
log_message "[1/4] 检查并停止运行中的服务..."
SERVICES=("dist-log-manager.service" "dist-log-worker.service")

if [ -n "$ROLE" ]; then
    SERVICES=("dist-log-$ROLE.service")
fi

if [ "$IS_ROOT" = true ] && command -v systemctl >/dev/null 2>&1; then
    # 自动通配扫描所有注册的服务 (支持 dist-log-manager 及任意多盘的 dist-log-worker-*.service)
    FOUND_SVCS=()
    for f in /etc/systemd/system/dist-log-*.service; do
        if [ -f "$f" ]; then
            FOUND_SVCS+=("$(basename "$f")")
        fi
    done
    if [ ${#FOUND_SVCS[@]} -eq 0 ]; then
        FOUND_SVCS=("dist-log-manager.service" "dist-log-worker.service")
    fi

    for svc in "${FOUND_SVCS[@]}"; do
        if [ -n "$ROLE" ] && [[ "$svc" != *"$ROLE"* ]]; then
            continue
        fi
        log_message "  ▶ 正在停止 Systemd 服务: $svc..."
        systemctl stop "$svc" 2>/dev/null || true
        systemctl disable "$svc" 2>/dev/null || true
        if [ -f "/etc/systemd/system/$svc" ]; then
            rm -f "/etc/systemd/system/$svc"
            log_message "  ▶ 已注销服务配置: /etc/systemd/system/$svc"
        fi
    done
    systemctl daemon-reload 2>/dev/null || true
    systemctl reset-failed 2>/dev/null || true
fi

# 4. 检查并终止可能的残留进程 (安全排除当前脚本自身)
log_message "[2/4] 检查并终止后台运行的孤儿进程..."
CURRENT_PID=$$
PIDS=$(pgrep -f "dist-log-analyzer (manager|worker)" 2>/dev/null || true)
if [ -z "$PIDS" ]; then
    PIDS=$(pgrep -f "/bin/dist-log-analyzer" 2>/dev/null || true)
fi

TARGET_PIDS=()
if [ -n "$PIDS" ]; then
    for p in $PIDS; do
        if [ "$p" != "$CURRENT_PID" ] && [ "$p" != "$PPID" ]; then
            CMDLINE=$(tr '\0' ' ' < "/proc/$p/cmdline" 2>/dev/null || true)
            if [[ "$CMDLINE" != *"uninstall.sh"* ]] && [[ "$CMDLINE" != *"install.sh"* ]]; then
                TARGET_PIDS+=("$p")
            fi
        fi
    done
fi

if [ ${#TARGET_PIDS[@]} -gt 0 ]; then
    log_message "  ▶ 发现运行中的 dist-log-analyzer 业务进程 (${TARGET_PIDS[*]}), 正在优雅退出..."
    for p in "${TARGET_PIDS[@]}"; do
        kill "$p" 2>/dev/null || true
    done
    sleep 1
    for p in "${TARGET_PIDS[@]}"; do
        if kill -0 "$p" 2>/dev/null; then
            kill -9 "$p" 2>/dev/null || true
        fi
    done
fi


# 5. 清理程序文件与二进制
log_message "[3/4] 清理安装程序文件与依赖..."
if [ -d "$INSTALL_DIR" ]; then
    if [ "$REMOVE_DATA" = true ]; then
        log_message "  ▶ 正在彻底删除安装目录: $INSTALL_DIR (包含数据与日志)..."
        rm -rf "$INSTALL_DIR"
    else
        log_message "  ▶ 正在清理程序二进制与脚本 (保留 $INSTALL_DIR/data)..."
        rm -rf "$INSTALL_DIR/bin" "$INSTALL_DIR/scripts" "$INSTALL_DIR/conf" "$INSTALL_DIR/rules" "$INSTALL_DIR/run" "$INSTALL_DIR/service.sh" "$INSTALL_DIR/install.sh"
        # 保留 data 目录，若目录已空则保留父级
        log_message "  ✔ 业务数据已安全保留在: $INSTALL_DIR/data"
    fi
else
    log_message "  ℹ 未检测到目录 $INSTALL_DIR，跳过文件清理"
fi

if [ "$REMOVE_DATA" = true ] && [ "$IS_ROOT" = true ]; then
    # 卸载并清理独立数据盘挂载点 /data/dist-log-storage
    if [ -d "/data/dist-log-storage" ]; then
        log_message "  ▶ 检测到多盘挂载目录 /data/dist-log-storage，正在安全卸载磁盘并清理挂载点..."
        for mnt in /data/dist-log-storage/disk-*; do
            if [ -d "$mnt" ]; then
                if mountpoint -q "$mnt" 2>/dev/null; then
                    log_message "  ▶ 正在卸载 $mnt..."
                    umount "$mnt" 2>/dev/null || true
                fi
                rmdir "$mnt" 2>/dev/null || true
            fi
        done
        # 清理 /etc/fstab 中含有 dist-log-storage 的行
        if [ -f "/etc/fstab" ]; then
            sed -i '/dist-log-storage/d' /etc/fstab 2>/dev/null || true
        fi
        rmdir "/data/dist-log-storage" 2>/dev/null || true
    fi
fi

# 6. 检查自动检测到的其它常见路径 (例如 /opt/dist-log-analyzer-manager 或 worker)
EXTRA_DIRS=("/opt/dist-log-analyzer-manager" "/opt/dist-log-analyzer-worker1")
for extra in "${EXTRA_DIRS[@]}"; do
    if [ "$INSTALL_DIR" != "$extra" ] && [ -d "$extra" ] && [ "$FORCE" = true ]; then
        log_message "  ▶ 连带清理测试实例目录: $extra..."
        rm -rf "$extra"
    fi
done

log_message "[4/4] 验证卸载状态..."
if pgrep -f "dist-log-analyzer (manager|worker)" >/dev/null 2>&1 || pgrep -f "/bin/dist-log-analyzer" >/dev/null 2>&1; then
    log_message "  [WARN] 仍有组件进程在运行，请执行 ps aux | grep dist-log-analyzer 排查"
else
    log_message "  ✔ 相关组件进程已全部停止退出"
fi

log_message "=================================================================="
log_message "          🎉 分布式系统日志分析系统已成功卸载！                   "
log_message "=================================================================="
