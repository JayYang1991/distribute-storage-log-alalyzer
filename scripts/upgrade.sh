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
# 分布式系统日志分析系统 - 一键平滑滚动升级工具 (带健康检查与自动回滚)
# ==============================================================================

set -e

INSTALL_DIR="${INSTALL_DIR:-/opt/dist-log-analyzer}"
if [ ! -d "$INSTALL_DIR" ] && [ -d "$HOME/.dist-log-analyzer" ]; then
    INSTALL_DIR="$HOME/.dist-log-analyzer"
fi

BIN="$INSTALL_DIR/bin/dist-log-analyzer"
BIN_BAK="$INSTALL_DIR/bin/dist-log-analyzer.bak"
NEW_TARGET="$1"

if [ -z "$NEW_TARGET" ]; then
    log_message "使用方法: $0 <新版本二进制或安装包路径 dist-log-analyzer 或 *.tar.gz>"
    log_message "示例: sudo $0 /tmp/dist-log-analyzer-linux-amd64.tar.gz"
    log_message "      sudo $0 /tmp/dist-log-analyzer"
    exit 1
fi

if [ ! -e "$NEW_TARGET" ]; then
    log_message "[ERROR] 未找到新版本文件或目录: $NEW_TARGET"
    exit 1
fi

TMP_DIR=""
NEW_BIN=""
PKG_SRC_DIR=""

if [ -f "$NEW_TARGET" ] && [[ "$NEW_TARGET" == *.tar.gz || "$NEW_TARGET" == *.tgz ]]; then
    TMP_DIR=$(mktemp -d /tmp/dist-upg-XXXXXX)
    log_message "  ▶ 正在解压升级包: $NEW_TARGET..."
    tar -zxvf "$NEW_TARGET" -C "$TMP_DIR" >/dev/null 2>&1
    NEW_BIN=$(find "$TMP_DIR" -type f -name "dist-log-analyzer" | head -n 1)
    PKG_SRC_DIR=$(find "$TMP_DIR" -type d -path "*/packages/agent-cli" | head -n 1)
    if [ -z "$PKG_SRC_DIR" ]; then
        PKG_SRC_DIR=$(find "$TMP_DIR" -type d -path "*/data/packages/agent-cli" | head -n 1)
    fi
elif [ -d "$NEW_TARGET" ]; then
    NEW_BIN=$(find "$NEW_TARGET" -type f -name "dist-log-analyzer" | head -n 1)
    PKG_SRC_DIR=$(find "$NEW_TARGET" -type d -path "*/packages/agent-cli" | head -n 1)
else
    NEW_BIN="$NEW_TARGET"
    bin_parent="$(cd "$(dirname "$NEW_BIN")" && pwd)"
    if [ -d "$bin_parent/../packages/agent-cli" ]; then
        PKG_SRC_DIR="$bin_parent/../packages/agent-cli"
    elif [ -d "$bin_parent/packages/agent-cli" ]; then
        PKG_SRC_DIR="$bin_parent/packages/agent-cli"
    fi
fi

if [ -z "$NEW_BIN" ] || [ ! -f "$NEW_BIN" ]; then
    [ -n "$TMP_DIR" ] && rm -rf "$TMP_DIR"
    log_message "[ERROR] 升级包中未检测到核心可执行文件 dist-log-analyzer！中止升级。"
    exit 1
fi

log_message "=================================================================="
log_message "  分布式系统日志分析系统 - 平滑版本升级"
log_message "  当前程序: $BIN"
log_message "  目标程序: $NEW_BIN"
log_message "=================================================================="

# 1. 验证新二进制是否具备执行能力并输出版本
log_message "[1/4] 验证新版本二进制合法性与架构兼容性..."
chmod +x "$NEW_BIN"
if ! "$NEW_BIN" --help >/dev/null 2>&1; then
    [ -n "$TMP_DIR" ] && rm -rf "$TMP_DIR"
    log_message "[ERROR] 新版本二进制执行测试失败（可能架构不兼容或二进制损坏）！中止升级。"
    exit 1
fi

# 2. 备份当前旧版本程序及数据库快照
log_message "[2/4] 备份当前运行版本与核心数据库快照..."
if [ -f "$BIN" ]; then
    cp -f "$BIN" "$BIN_BAK"
fi

TIMESTAMP=$(date +%Y%m%d_%H%M%S)
BACKUP_DIR="$INSTALL_DIR/backups"
mkdir -p "$BACKUP_DIR"
for db_candidate in "$INSTALL_DIR/data/analyzer.db" /data/data/analyzer.db /data/dist-log-manager/data/analyzer.db; do
    if [ -f "$db_candidate" ]; then
        log_message "  ✔ 备份核心数据库快照: $db_candidate -> $BACKUP_DIR/analyzer_db_pre_upgrade_$TIMESTAMP.db"
        cp -f "$db_candidate" "$BACKUP_DIR/analyzer_db_pre_upgrade_$TIMESTAMP.db" 2>/dev/null || true
    fi
done

# 3. 替换二进制与同步更新 Agent 客户端安装包
log_message "[3/4] 替换为新版本程序与配套资源..."
cp -f "$NEW_BIN" "$BIN"
chmod +x "$BIN"

if [ -n "$PKG_SRC_DIR" ] && [ -d "$PKG_SRC_DIR" ] && [ "$(ls -A "$PKG_SRC_DIR" 2>/dev/null)" ]; then
    log_message "  ▶ 发现配套 Agent 客户端安装包，正在同步更新最新版本..."
    for target_pkg_dir in "$INSTALL_DIR/packages/agent-cli" "$INSTALL_DIR/data/packages/agent-cli" /data/dist-log-manager/data/packages/agent-cli; do
        if [ -d "$(dirname "$target_pkg_dir")" ]; then
            mkdir -p "$target_pkg_dir"
            cp -rf "$PKG_SRC_DIR"/* "$target_pkg_dir/" 2>/dev/null || true
            log_message "  ✔ [客户端安装包] 已同步更新至: $target_pkg_dir"
        fi
    done
fi

if [ -n "$TMP_DIR" ]; then
    rm -rf "$TMP_DIR"
fi

# 4. 重启关联的全部 systemd 服务并执行存活健康检查
log_message "[4/4] 滚动重启受影响的服务并执行健康自检..."
SERVICES_TO_CHECK=()

if command -v systemctl >/dev/null 2>&1; then
    for s in $(systemctl list-units --type=service --state=running --no-pager | grep -E "dist-log-manager|dist-log-worker" | awk '{print $1}'); do
        log_message "  ▶ 正在平滑重启服务: $s..."
        systemctl restart "$s"
        SERVICES_TO_CHECK+=("$s")
    done
fi

# 等待 2 秒检测存活
sleep 2

ALL_HEALTHY=true
for s in "${SERVICES_TO_CHECK[@]}"; do
    if systemctl is-active --quiet "$s"; then
        log_message "  ✔ 服务 $s 健康自检通过 (active)！"
    else
        log_message "  ❌ 服务 $s 重启后未处于 active 状态！"
        ALL_HEALTHY=false
    fi
done

if [ "$ALL_HEALTHY" = false ]; then
    log_message ""
    log_message "=================================================================="
    log_message "  🚨 升级健康自检失败！触发自动秒级回滚！"
    log_message "=================================================================="
    if [ -f "$BIN_BAK" ]; then
        cp -f "$BIN_BAK" "$BIN"
        for s in "${SERVICES_TO_CHECK[@]}"; do
            log_message "  ▶ 正在回滚重启服务: $s..."
            systemctl restart "$s" || true
        done
        log_message "  ✔ 已自动安全回滚至上一稳定版本！"
    fi
    exit 1
fi

log_message ""
log_message "=================================================================="
log_message "  🎉 系统升级成功！所有服务运行正常并已生效最新版本！"
log_message "  ▶ 备份版本保留在: $BIN_BAK"
log_message "  ▶ 若后续出现异常，可随时执行 ./rollback.sh 一键原路回滚"
log_message "=================================================================="
