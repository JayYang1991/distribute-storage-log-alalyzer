#!/usr/bin/env bash
# 一键安装仓库 Git Hooks
set -e

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

chmod +x .githooks/pre-commit tools/js_linter/check_js.js
git config core.hooksPath .githooks

echo "✔ Git Hooks 已成功安装！当前核心钩子路径指向: $(git config core.hooksPath)"
echo "✔ 每次 git commit 时将自动对 JS 脚本执行语法与未声明变量静态体检。"
