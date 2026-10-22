#!/usr/bin/env bash
cd "$(dirname "$0")"
if [ ! -f config.json ] && [ -f config.example.json ]; then
    echo "[Agent-CLI] config.json not found. Initializing from config.example.json..."
    cp config.example.json config.json
fi
echo "[Agent-CLI] Running in foreground. Press Ctrl+C to stop."
echo
./agent-cli run
