#!/usr/bin/env bash
set -e
cd "$(dirname "$0")"
if [ ! -f config.json ] && [ -f config.example.json ]; then
    echo "[Agent-CLI] config.json not found. Initializing from config.example.json..."
    cp config.example.json config.json
fi
echo "[Agent-CLI] Starting background daemon..."
./agent-cli daemon start
echo
./agent-cli daemon status
