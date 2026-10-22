#!/usr/bin/env bash
set -e
cd "$(dirname "$0")"
echo "[Agent-CLI] Starting background daemon..."
./agent-cli daemon start
echo
./agent-cli daemon status
