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
# 分布式系统日志分析系统 - 一键打包生成安装包脚本
# 目标架构: Linux x86_64 (amd64) 纯静态单二进制 (CGO_ENABLED=0)
# 特性: 零外部依赖，内嵌 Web 前端资产，可在 RedHat/CentOS 7/8/9、Rocky Linux、AlmaLinux 直接安装
# ==============================================================================

set -e

PROJECT_ROOT="$(cd "$(dirname "$0")" && pwd)"
export GOCACHE="${GOCACHE:-$PROJECT_ROOT/.gocache}"
mkdir -p "$GOCACHE"
PACKAGE_NAME="dist-log-analyzer-linux-amd64"
DIST_DIR="$PROJECT_ROOT/dist"
STAGE_DIR="$DIST_DIR/$PACKAGE_NAME"

log_message "=================================================================="
log_message "    分布式系统日志分析系统 - 一键生成部署安装包                    "
log_message "=================================================================="

# 1. 查找 Go 编译器
if command -v go >/dev/null 2>&1; then
    GO_CMD="go"
elif [ -f "/home/jason/sdk/go/bin/go" ]; then
    GO_CMD="/home/jason/sdk/go/bin/go"
else
    log_message "[ERROR] 未检测到 Go 编译环境！"
    exit 1
fi

# 自动解析构建版本号 (优先读取环境变量 GITHUB_REF_NAME 或 git describe，默认 1.1.4)
BUILD_VERSION="${GITHUB_REF_NAME:-}"
if [ -z "$BUILD_VERSION" ]; then
    BUILD_VERSION=$(git describe --tags --always 2>/dev/null || echo "1.1.4")
fi
BUILD_VERSION="${BUILD_VERSION#v}" # 去掉前导 v
BASE_VERSION=$(echo "$BUILD_VERSION" | cut -d'-' -f1)
GIT_COMMIT=$(git rev-parse --short HEAD 2>/dev/null || echo "0eb84b4")
BUILD_TIME=$(date -u +"%Y-%m-%dT%H:%M:%SZ")
FULL_VERSION="${BASE_VERSION}-${GIT_COMMIT}"

log_message "[1/4] 编译纯静态可执行二进制 (版本: $FULL_VERSION, CGO_ENABLED=0, GOOS=linux, GOARCH=amd64)..."
mkdir -p "$PROJECT_ROOT/bin"
cd "$PROJECT_ROOT"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $GO_CMD build -ldflags="-s -w -X 'main.Version=$FULL_VERSION' -X 'dist-log-analyzer/internal/config.Version=$FULL_VERSION' -X 'dist-log-analyzer/internal/config.GitCommit=$GIT_COMMIT' -X 'dist-log-analyzer/internal/config.BuildTime=$BUILD_TIME'" -o "$PROJECT_ROOT/bin/dist-log-analyzer" ./cmd/analyzer

# 校验编译产物
if ! file "$PROJECT_ROOT/bin/dist-log-analyzer" | grep -q "statically linked"; then
    log_message "[WARN] 编译产物可能并非静态链接，请核对 CGO_ENABLED=0 环境变量！"
fi

log_message "[2/4] 构造安装包发布目录结构与内置客户端..."
mkdir -p "$DIST_DIR"
rm -rf "$STAGE_DIR"
mkdir -p "$STAGE_DIR/bin" "$STAGE_DIR/scripts" "$STAGE_DIR/conf" "$STAGE_DIR/rules" "$STAGE_DIR/logs" "$STAGE_DIR/run" "$STAGE_DIR/packages/agent-cli"

# 自动确保 Agent 客户端各平台安装包已编译构建
if [ ! -d "$PROJECT_ROOT/dist/agent-cli" ] || [ ! -f "$PROJECT_ROOT/dist/agent-cli/agent-cli-windows-amd64.zip" ] || ! grep -q "$GIT_COMMIT" "$PROJECT_ROOT/dist/agent-cli/linux-amd64/agent-cli-release.json" 2>/dev/null; then
    log_message "  ▶ 自动编译各平台最新 Agent CLI 客户端安装包 (版本: v${FULL_VERSION})..."
    AGENT_CLI_VERSION="v${FULL_VERSION}" bash "$PROJECT_ROOT/tools/build_agent_cli.sh"
fi

# 复制核心二进制
cp -f "$PROJECT_ROOT/bin/dist-log-analyzer" "$STAGE_DIR/bin/dist-log-analyzer"
chmod +x "$STAGE_DIR/bin/dist-log-analyzer"

# 复制 Agent 客户端安装包至包内托管目录 (仅打包最终压缩包与校验文件，严禁打包中间编译临时目录)
if [ -d "$PROJECT_ROOT/dist/agent-cli" ]; then
    cp -f "$PROJECT_ROOT/dist/agent-cli"/*.tar.gz "$PROJECT_ROOT/dist/agent-cli"/*.zip "$PROJECT_ROOT/dist/agent-cli"/*SHA256* "$STAGE_DIR/packages/agent-cli/" 2>/dev/null || true
    log_message "  ✔ [客户端安装包] 已将各平台最新 Agent 客户端打包内置入 Manager 发布包 (packages/agent-cli)"
fi

# 复制脚本
cp -f "$PROJECT_ROOT/scripts/install.sh" "$STAGE_DIR/install.sh"
cp -f "$PROJECT_ROOT/scripts/install.sh" "$STAGE_DIR/scripts/install.sh"
cp -f "$PROJECT_ROOT/scripts/uninstall.sh" "$STAGE_DIR/uninstall.sh"
cp -f "$PROJECT_ROOT/scripts/service.sh" "$STAGE_DIR/scripts/service.sh"
cp -f "$PROJECT_ROOT/scripts/backup.sh" "$STAGE_DIR/scripts/backup.sh"
cp -f "$PROJECT_ROOT/scripts/restore.sh" "$STAGE_DIR/scripts/restore.sh"
cp -f "$PROJECT_ROOT/scripts/upgrade.sh" "$STAGE_DIR/scripts/upgrade.sh"
cp -f "$PROJECT_ROOT/scripts/rollback.sh" "$STAGE_DIR/scripts/rollback.sh"
chmod +x "$STAGE_DIR/install.sh" "$STAGE_DIR/uninstall.sh" "$STAGE_DIR/scripts/"*.sh

# 生成包内自描述版本元数据文件
echo "$FULL_VERSION" > "$STAGE_DIR/VERSION"
cat > "$STAGE_DIR/conf/version.json" <<EOF
{
  "version": "$FULL_VERSION",
  "base_version": "$BASE_VERSION",
  "git_commit": "$GIT_COMMIT",
  "build_time": "$BUILD_TIME"
}
EOF

# 生成默认配置文件模版
cat > "$STAGE_DIR/conf/config.example.json" <<EOF
{
  "role": "manager",
  "port": 8080,
  "listen_host": "0.0.0.0",
  "data_dir": "./data",
  "log_dir": "./logs",
  "log_level": "info",
  "cluster_token": "dist-log-cluster-secret-token"
}
EOF

# 生成包内快速指引
cat > "$STAGE_DIR/README.md" <<EOF
# 分布式系统日志分析系统 (Distributed System Log Analyzer)

## 快速安装
\`\`\`bash
# 1. 安装管理节点 Manager (默认端口 8080)
sudo ./install.sh --role=manager

# 2. 安装业务节点 Worker (默认端口 8081)
sudo ./install.sh --role=worker --manager-url=http://<管理节点IP>:8080
\`\`\`

## 服务管理命令
- 查看状态: \`./scripts/service.sh status\` (或 \`systemctl status dist-log-manager\`)
- 停止服务: \`./scripts/service.sh stop\`   (或 \`systemctl stop dist-log-manager\`)
- 重启服务: \`./scripts/service.sh restart\`(或 \`systemctl restart dist-log-manager\`)

## 一键卸载
- 安全卸载 (保留历史数据): \`sudo ./uninstall.sh\`
- 彻底卸载 (清除全部数据): \`sudo ./uninstall.sh --purge -y\`
EOF

log_message "[3/4] 打包生成归档压缩包 ($PACKAGE_NAME.tar.gz)..."
cd "$DIST_DIR"
tar -zcvf "$PACKAGE_NAME.tar.gz" "$PACKAGE_NAME" >/dev/null

log_message "[4/4] 计算 SHA256 校验和..."
sha256sum "$PACKAGE_NAME.tar.gz" > "$PACKAGE_NAME.tar.gz.sha256"

ARCHIVE_PATH="$DIST_DIR/$PACKAGE_NAME.tar.gz"
ARCHIVE_SIZE=$(du -h "$ARCHIVE_PATH" | awk '{print $1}')

log_message ""
log_message "=================================================================="
log_message "    🎉 安装包打包成功！                                           "
log_message "=================================================================="
log_message "  ▶ 安装包文件: $ARCHIVE_PATH ($ARCHIVE_SIZE)"
log_message "  ▶ 校验和文件: $DIST_DIR/$PACKAGE_NAME.tar.gz.sha256"
log_message ""
log_message "  ▶ 交付使用方法 (在目标机器上直接执行):"
log_message "     tar -zxvf $PACKAGE_NAME.tar.gz"
log_message "     cd $PACKAGE_NAME"
log_message "     sudo ./install.sh       # 一键安装"
log_message "     sudo ./uninstall.sh     # 一键卸载"
log_message "=================================================================="
