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
# 分布式系统日志分析系统 - 一键推送 Tag 触发 GitHub 自动构建发布 Release
# ==============================================================================

set -e

PROJECT_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$PROJECT_ROOT"

log_message "=================================================================="
log_message "    🚀 推送 Git Tag 触发 GitHub 自动编译发布 Release              "
log_message "=================================================================="

# 1. 检查 git 状态
if [ -n "$(git status --porcelain)" ]; then
    log_message "[WARN] 检测到工作区有未提交的变更！"
    git status -s
    read -r -p "[$(date -u '+%Y-%m-%dT%H:%M:%SZ')] 是否先自动提交这些变更并推送到 main 分支？[Y/n]: " COMMIT_CHOICE
    if [ "$COMMIT_CHOICE" != "n" ] && [ "$COMMIT_CHOICE" != "N" ]; then
        read -r -p "[$(date -u '+%Y-%m-%dT%H:%M:%SZ')] 请输入提交信息 (默认: chore: update and prepare release): " MSG
        if [ -z "$MSG" ]; then MSG="chore: update and prepare release"; fi
        git add .
        git commit -m "$MSG"
        log_message "[INFO] 正在推送到远程 main 分支..."
        git push origin main
    fi
fi

# 2. 列出已有最近的 tag
log_message ""
log_message "▶ 最近已有的 Tags:"
git tag --sort=-v:refname | head -n 5 || log_message "(暂无 tags)"

log_message ""
read -r -p "[$(date -u '+%Y-%m-%dT%H:%M:%SZ')] 请输入要发布的版本 Tag (例如 v1.0.0): " RELEASE_TAG
if [ -z "$RELEASE_TAG" ]; then
    log_message "[ERROR] Tag 不能为空！"
    exit 1
fi

# 格式校验建议 (以 v 开头)
if [[ "$RELEASE_TAG" != v* ]]; then
    RELEASE_TAG="v$RELEASE_TAG"
fi

# 检查 tag 是否已存在
if git rev-parse "$RELEASE_TAG" >/dev/null 2>&1; then
    log_message "[WARN] Tag $RELEASE_TAG 在本地已存在！"
    read -r -p "[$(date -u '+%Y-%m-%dT%H:%M:%SZ')] 是否删除旧 Tag 并重新创建？[y/N]: " OVERWRITE
    if [ "$OVERWRITE" == "y" ] || [ "$OVERWRITE" == "Y" ]; then
        git tag -d "$RELEASE_TAG"
        git push origin --delete "$RELEASE_TAG" 2>/dev/null || true
    else
        log_message "已取消操作。"
        exit 0
    fi
fi

# 3. 创建 Tag
log_message "[1/2] 创建本地 Git 标签: $RELEASE_TAG..."
git tag -a "$RELEASE_TAG" -m "Release $RELEASE_TAG: 分布式系统日志分析系统"

# 4. 推送 Tag
log_message "[2/2] 推送 Tag 到远程 GitHub 仓库 (git push origin $RELEASE_TAG)..."
git push origin "$RELEASE_TAG"

log_message ""
log_message "=================================================================="
log_message "    🎉 Tag 推送成功！GitHub Actions 自动化流水线已触发！          "
log_message "=================================================================="
log_message "  ▶ 触发标签: $RELEASE_TAG"
log_message "  ▶ 您可前往 GitHub 仓库 Actions 页面查看实时构建流水线:"
log_message "     https://github.com/JayYang1991/distribute-storage-log-alalyzer/actions"
log_message "  ▶ 构建完成后，发布包将自动挂载至 Releases 页面:"
log_message "     https://github.com/JayYang1991/distribute-storage-log-alalyzer/releases"
log_message "=================================================================="
