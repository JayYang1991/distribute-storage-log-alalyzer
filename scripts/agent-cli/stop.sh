#!/usr/bin/env bash
cd "$(dirname "$0")"
echo "[Agent-CLI] Stopping daemon..."
./agent-cli daemon stop
