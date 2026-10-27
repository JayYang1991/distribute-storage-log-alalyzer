#!/usr/bin/env bash

# Timestamp human messages only; keep captured values and generated files raw.
log_message() {
    local console_message console_line
    console_message=$(builtin echo "$@")
    while IFS= read -r console_line; do
        builtin printf '[%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$console_line"
    done <<< "$console_message"
}
# 一键安装仓库 Git Hooks
set -e

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

chmod +x .githooks/pre-commit tools/js_linter/check_js.js
git config core.hooksPath .githooks

log_message "✔ Git Hooks 已成功安装！当前核心钩子路径指向: $(git config core.hooksPath)"
log_message "✔ 每次 git commit 时将自动对 JS 脚本执行语法与未声明变量静态体检。"
